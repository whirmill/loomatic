"""mux-service's generic lifecycle and runner in process, against the in-memory fake provider (fake_provider.py).

What mux_service.core and mux_service.runner ask of a provider, whatever the multiplexer: start opens svc-<name> in the
dedicated `services` workspace (created once, a gone one opened again) or a pinned one, with only the runner on its
command line, records the pane's IDs and waits for the runner (or its --ready line); a duplicate, a stray labeled pane
anywhere, a bad --ready or --cwd are refused before anything opens; a failed open puts the previous record back, never
over a newer one; restart stops and starts again with the recorded spec, lane and pin; stop marks, interrupts, waits,
closes, verifies and keeps a stopped record, never touching a pane that is not the service's and never clearing a
newer start's mark; list says each state; the pane-state hook (`closed`) needs its capability. The runner: its header
and exit lines, its respawn backoff, a Ctrl-C by hand, a hangup, a stop, the lane's markers, the login shell after
it, and how it tells the user by the program-status capability (a status report and an OSC 9 notice on a failure where
the provider shows a program's status, a notification per transition where it does not).

The scenarios the retired subprocess suites (test_mux_rex_service, test_mux_conformance_service) ran once per
provider run here once (#211); the providers' own primitives are the contract suite's (test_mux_provider_contract.py),
and the hooks of a pane an older herdr-service started the Herdr provider's suite's (test_mux_herdr_provider.py).
"""
from __future__ import annotations

import argparse
import calendar
import fcntl
import json
import os
import re
import signal
import subprocess
import sys
import threading
import time
from collections.abc import Iterator, Mapping
from pathlib import Path
from typing import Any

import pytest

import mux_provider
import mux_shared
from fake_provider import FakeProvider
from mux_service import core, runner
from mux_shared import Capability

STATUS = Capability.PROGRAM_STATUS
HOOK = Capability.PANE_STATE_HOOK


@pytest.fixture(autouse=True)
def environ() -> Iterator[None]:
    """The runner adds a lane's markers to its own environment (its shell keeps them): put the test process's back."""
    saved = dict(os.environ)
    yield
    os.environ.clear()
    os.environ.update(saved)


@pytest.fixture
def home(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    monkeypatch.setenv("XDG_STATE_HOME", str(tmp_path / "state"))
    for name in list(os.environ):
        if name.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "MUX_SERVICE_", "REX_", "HERDR_")):
            monkeypatch.delenv(name)
    monkeypatch.setenv("MUX_SERVICE_STOP_S", "2")
    monkeypatch.setenv("MUX_SERVICE_POLL_S", "0.02")
    monkeypatch.setenv("SHELL", "/bin/sh")
    (tmp_path / "project").mkdir()
    return tmp_path


@pytest.fixture
def signals() -> Iterator[None]:
    """The runner installs its own handlers: put the test process's back."""
    saved = {signum: signal.getsignal(signum) for signum in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT)}
    yield
    for signum, handler in saved.items():
        signal.signal(signum, handler)


@pytest.fixture
def no_exec(monkeypatch: pytest.MonkeyPatch) -> list[tuple[str, list[str], dict[str, str]]]:
    """The runner's login shell at the end: recorded (with the environment it would get), never exec'd."""
    seen: list[tuple[str, list[str], dict[str, str]]] = []
    monkeypatch.setattr(os, "execv", lambda shell, argv: seen.append((shell, list(argv), dict(os.environ))))
    return seen


class RunningFake(FakeProvider):
    """The fake provider whose panes start a stand-in runner: a real `sleep` process recorded as the runner (its PID
    and start time, as the runner records them) once the record names the pane, marked up when the start waits for
    --ready. Ctrl-C ends it (recording the stop as the runner does on a stop), a close hangs it up."""

    def __init__(self, *capabilities: Capability, begin: bool = True, ready: bool = True) -> None:
        super().__init__(frozenset(capabilities), error=core.service_error, workspaces={"ws1": "work", "ws2": "other"})
        self.service: core.ServiceCore | None = None
        self.begin, self.ready = begin, ready
        self.procs: dict[str, subprocess.Popen[bytes]] = {}
        self.fail_open: str | None = None  # an error code open_pane raises once
        self.on_open: Any = None  # called (before the pane opens) with its label

    def launched(self, ids: Mapping[str, Any], argv: list[str]) -> None:
        if not self.begin:
            return
        name, token = argv[argv.index("run") + 1], argv[argv.index("--token") + 1]
        pane = str(ids["pane_id"])

        def run() -> None:
            assert self.service is not None
            proc = subprocess.Popen(["sleep", "60"], start_new_session=True)
            self.procs[pane] = proc
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline:
                data = self.service.store.read_record(name) or {}
                if data.get("token") == token and data.get("pane_id") == pane:
                    break
                time.sleep(0.01)
            self.service.store.update(name, token, runner_pid=proc.pid,
                                      runner_started=mux_shared.pid_started(proc.pid))
            if self.ready and data.get("ready"):
                self.service.mark_up(name, lambda record: record.get("token") == token)

        threading.Thread(target=run, daemon=True).start()

    def opening(self, call: str, workspace: str, label: str) -> None:
        if self.on_open:
            self.on_open(label)
        if self.fail_open and (call == "open_pane" or self.fail_open != mux_provider.WORKSPACE_GONE):
            code, self.fail_open = self.fail_open, None
            self._call(call, workspace, label)
            raise self.error(f"no fake workspace {workspace}" if code == mux_provider.WORKSPACE_GONE else "refused",
                             code)

    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> dict:
        self.opening("open_pane", workspace, label)
        ids = super().open_pane(workspace, label, cwd, argv, env)
        self.launched(ids, argv)
        return ids

    def open_workspace(self, workspace_label: str, label: str, cwd: Path, argv: list[str],
                       env: Mapping[str, str]) -> dict:
        self.opening("open_workspace", workspace_label, label)
        ids = super().open_workspace(workspace_label, label, cwd, argv, env)
        self.launched(ids, argv)
        return ids

    def send_keys(self, pane: str, *keys: str) -> None:
        super().send_keys(pane, *keys)
        proc = self.procs.get(pane)
        if "ctrl+c" in keys and proc and proc.poll() is None and not getattr(self, "stubborn", False):
            proc.kill()
            proc.wait()
            assert self.service is not None
            for name in self.service.store.names():  # the runner records the stop it was asked for
                data = self.service.store.read_record(name) or {}
                if data.get("pane_id") == pane and self.service.stopping(data):
                    data["stopped_at"] = time.time()
                    data.pop("runner_pid", None)
                    data.pop("runner_started", None)
                    self.service.store.write_record(name, data)

    def close_pane(self, pane: str) -> None:
        super().close_pane(pane)
        proc = self.procs.get(pane)
        if proc and proc.poll() is None:
            proc.kill()
            proc.wait()

    def cleanup(self) -> None:
        for proc in self.procs.values():
            if proc.poll() is None:
                proc.kill()
                proc.wait()


ENTRY = core.Entry(prog="mux-service", doc="Run a service.\n\nMore.", runner=Path("/lib/mux-service-runner.py"),
                   state_parts=("svc",), pretty=False)


@pytest.fixture
def made(home: Path) -> Iterator[list[RunningFake]]:
    fakes: list[RunningFake] = []
    yield fakes
    for fake in fakes:
        fake.cleanup()


def service(made: list[RunningFake], *capabilities: Capability, **options: Any) -> tuple[core.ServiceCore, RunningFake]:
    fake = RunningFake(*capabilities, **options)
    fake.own = fake.add_pane("caller")
    made.append(fake)
    svc = core.ServiceCore(fake, ENTRY)
    fake.service = svc
    return svc, fake


def start(svc: core.ServiceCore, home: Path, name: str, *command: str, ready: str | None = None,
          respawn: float | None = None, workspace: str | None = None, timeout_s: float = 5,
          cwd: str | None = None) -> int:
    args = argparse.Namespace(name=name, cwd=cwd or str(home / "project"), ready=ready, timeout_s=timeout_s,
                              respawn=respawn, workspace=workspace, command=list(command or ("sleep", "60")),
                              lane_guard=None, lane_allow=None)
    return svc.start(args)


def panes(fake: FakeProvider, label: str) -> list[str]:
    return [pane.pane_id for pane in fake.table.values() if pane.label == label]


# start -----------------------------------------------------------------------------------------------------------

def test_start_opens_the_services_workspace_once_records_the_pane_and_refuses_a_duplicate(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web", "npm", "run", "dev", ready="Listening") == 0
    [pane] = panes(fake, "svc-web")
    record = svc.store.read_record("web")
    workspace = record["workspace_id"]
    assert fake.workspaces_by_id[workspace] == "services" and ("open_workspace", "services", "svc-web") in fake.calls
    assert fake.table[pane].argv == [sys.executable, "-B", "/lib/mux-service-runner.py", "run", "web", "--token",
                                     record["token"], "--", "npm", "run", "dev"]
    assert fake.table[pane].env == {"FAKE_CLI": "/fake/cli", "XDG_STATE_HOME": str(home / "state"),
                                    "MUX_SERVICE_STOP_S": "2", "MUX_SERVICE_POLL_S": "0.02"}
    assert (record["pane_id"], record["health"], record["backend"], record["session_label"]) == (
        pane, "up", "fake", "services")
    assert (record["cwd"], record["command"], record["ready"], record["timeout_s"], record["respawn"]) == (
        str((home / "project").resolve()), ["npm", "run", "dev"], "Listening", 5, None)
    assert "workspace_override" not in record
    out = capsys.readouterr().out
    assert out == f"started web: workspace {workspace}, pane {pane}; stop with: mux-service stop web\n"
    # A second service opens in the same services workspace; the first one's name is refused while it runs.
    assert start(svc, home, "api", "true") == 0
    assert svc.store.read_record("api")["workspace_id"] == workspace
    assert [call for call in fake.calls if call[0] == "open_workspace"] == [("open_workspace", "services", "svc-web")]
    with pytest.raises(core.ServiceError, match=rf"web already has pane {pane} \(running\); restart it: mux-service "
                                                r"restart web, or stop it: mux-service stop web"):
        start(svc, home, "web", "true")
    assert len(panes(fake, "svc-web")) == 1


def test_start_says_its_respawn_and_a_machine_names_itself_in_the_hints(made, home, capsys, monkeypatch) -> None:
    monkeypatch.setenv("MUX_SERVICE_MACHINE", "box2")
    svc, fake = service(made)
    assert start(svc, home, "tunnel", "ssh", "-N", "box", respawn=0.5) == 0
    out = capsys.readouterr().out
    assert out.endswith("; stop with: mux-service stop tunnel --machine box2; respawns 0.5 s after each exit\n")
    assert svc.store.read_record("tunnel")["machine"] == "box2"


def test_a_named_workspace_is_pinned_and_services_is_the_unpinned_default(made, home) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web", workspace="other") == 0
    record = svc.store.read_record("web")
    assert (record["workspace_id"], record["session_label"], record["workspace_override"]) == ("ws2", "other", True)
    assert start(svc, home, "api", workspace="services") == 0  # the default label: unpinned, created when missing
    record = svc.store.read_record("api")
    assert fake.workspaces_by_id[record["workspace_id"]] == "services" and "workspace_override" not in record


def test_a_services_workspace_gone_meanwhile_is_opened_again(made, home) -> None:
    svc, fake = service(made)
    fake.workspaces_by_id["ws9"] = "services"
    fake.fail_open = mux_provider.WORKSPACE_GONE  # it went between the lookup and the open
    assert start(svc, home, "web") == 0
    record = svc.store.read_record("web")
    assert record["workspace_id"] != "ws9" and fake.workspaces_by_id[record["workspace_id"]] == "services"
    # A pinned workspace that is gone is the user's to fix: refused, no record left.
    fake.fail_open = mux_provider.WORKSPACE_GONE
    with pytest.raises(core.ServiceError, match="no fake workspace ws2"):
        start(svc, home, "api", workspace="ws2")
    assert svc.store.read_record("api") is None


def test_ready_and_cwd_are_checked_before_anything_opens(made, home) -> None:
    svc, fake = service(made)
    with pytest.raises(core.ServiceError, match=r"--ready '\[' is not a valid regex"):
        start(svc, home, "web", ready="[")
    with pytest.raises(core.ServiceError, match=r"--cwd .*missing is not a directory"):
        start(svc, home, "web", cwd=str(home / "missing"))
    assert svc.store.read_record("web") is None and panes(fake, "svc-web") == []
    assert not [call for call in fake.calls if call[0] in ("open_pane", "open_workspace")]


def test_without_ready_start_waits_for_the_runner_and_fails_when_it_never_begins(made, home, monkeypatch) -> None:
    monkeypatch.setattr(core, "START_S", 0.3)
    svc, fake = service(made, begin=False)
    fake.table[fake.own].screen = ""
    with pytest.raises(core.ServiceError) as failed:
        start(svc, home, "web", "sleep", "60")
    [pane] = panes(fake, "svc-web")
    assert str(failed.value).startswith("web: its runner did not begin within 0.3 s. web: workspace ")
    assert f"pane {pane}; stop with: mux-service stop web" in str(failed.value)


def test_not_ready_says_its_last_output_and_leaves_the_service_up(made, home) -> None:
    svc, fake = service(made, ready=False)

    def screen(label: str) -> None:
        threading.Timer(0.05, lambda: [setattr(pane, "screen", "booting\nTraceback: port 8000 already in use\n")
                                       for pane in fake.table.values() if pane.label == label]).start()

    fake.on_open = screen
    with pytest.raises(core.ServiceError) as failed:
        start(svc, home, "api", "./serve", ready="ready", timeout_s=0.5)
    message = str(failed.value)
    assert message.startswith("api not ready after 0.5 s; it is still running. api: workspace ")
    assert message.endswith("\nbooting\nTraceback: port 8000 already in use")
    record = svc.store.read_record("api")
    assert record["health"] == "starting" and record["pane_id"] in fake.table  # up for you to inspect or stop
    assert svc.state_of("api", record)[0] == "running, not ready yet"


def test_a_start_that_is_not_ready_keeps_the_previous_spec_for_restart_and_stop(made, home) -> None:
    """A start over a stopped service that is not ready keeps the previous spec (retry_spec, as herdr-service did):
    `restart` and `stop` go back to it; a start that succeeds drops it (test_herdr_service's
    test_readiness_failure_leaves_pane_inspectable_and_preserves_the_previous_spec, on both providers)."""
    svc, fake = service(made)
    assert start(svc, home, "web", "old", workspace="other") == 0
    assert svc.stop(["web"]) == 0
    assert start(svc, home, "web", "fine") == 0  # a start that succeeds keeps no previous spec
    assert "retry_spec" not in svc.store.read_record("web")
    for then in ("restart", "stop"):
        assert svc.stop(["web"]) == 0
        assert svc.store.read_record("web")["command"] == ["fine"]
        before = svc.store.read_record("web")
        fake.ready = False
        with pytest.raises(core.ServiceError, match=r"^web not ready after 0\.3 s; it is still running\."):
            start(svc, home, "web", "new", ready="ready", timeout_s=0.3)
        fake.ready = True
        record = svc.store.read_record("web")
        assert record["command"] == ["new"] and svc.state_of("web", record)[0] == "running, not ready yet"
        assert record.get("retry_spec") == {key: before[key] for key in core.LAUNCH_SPEC
                                        if key in before and key != "token"}
        if then == "restart":
            assert svc.restart("web", None) == 0
            record = svc.store.read_record("web")
            assert (record["command"], record["ready"], record["workspace_id"]) == (["fine"], None,
                                                                                   before["workspace_id"])
            assert "retry_spec" not in record
        else:
            assert svc.stop(["web"]) == 0
            record = svc.store.read_record("web")
            assert (record["command"], record["workspace_id"]) == (["fine"], before["workspace_id"])
            assert "retry_spec" not in record and record["stopped_at"]

def test_an_exit_before_ready_and_a_pane_closed_before_ready_end_the_wait_at_once(made, home) -> None:
    svc, fake = service(made, ready=False)

    def exits(label: str) -> None:
        def later() -> None:
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline:
                data = svc.store.read_record("boom") or {}
                if data.get("runner_pid"):
                    break
                time.sleep(0.01)
            data["exits"], data["exit"] = 1, {"code": 4, "at": time.time()}
            svc.store.write_record("boom", data)
        threading.Thread(target=later, daemon=True).start()

    fake.on_open = exits
    began = time.monotonic()
    with pytest.raises(core.ServiceError, match=r"^boom exited before it was ready \(exit code 4\)\. boom: "):
        start(svc, home, "boom", ready="ready", timeout_s=30)
    assert time.monotonic() - began < 10
    fake.on_open = lambda label: threading.Timer(0.1, lambda: [fake.vanish(pane) for pane in panes(fake, label)]).start()
    with pytest.raises(core.ServiceError, match=r"^gone: its pane closed before it was ready\. gone: "):
        start(svc, home, "gone", ready="ready", timeout_s=30)


def test_a_stray_labeled_pane_anywhere_is_refused_with_the_providers_read_hint(made, home) -> None:
    svc, fake = service(made)
    stray = fake.add_pane("svc-web", "ws2")
    with pytest.raises(core.ServiceError) as refused:
        start(svc, home, "web")
    assert str(refused.value) == (f"pane {stray} is labeled svc-web but mux-service has no record of it (left over or "
                                  f"started by hand); read it (fake read {stray}) and close it yourself, then start "
                                  "again")
    assert svc.store.read_record("web") is None and ("list_panes", None) in fake.calls


def test_a_failed_open_puts_the_previous_record_back_and_never_over_a_newer_one(made, home) -> None:
    svc, fake = service(made)
    stopped = {"cwd": "/srv", "command": ["old"], "token": "old1", "stopped_at": time.time() - 9,
               "workspace_id": "ws1"}
    svc.store.write_record("web", stopped)
    fake.fail_open = "injected_failure"
    with pytest.raises(core.ServiceError, match="refused"):
        start(svc, home, "web")
    assert svc.store.read_record("web") == stopped  # its restart spec kept
    svc.store.record_path("web").unlink()
    fake.fail_open = "injected_failure"
    with pytest.raises(core.ServiceError):
        start(svc, home, "web")
    assert svc.store.read_record("web") is None  # nothing was there before
    # A newer start replaced the record while this one opened: its failure leaves the newer record alone.
    newer = {"cwd": "/srv", "command": ["new"], "token": "new1", "workspace_id": "ws1", "pane_id": "ws1:p77"}
    fake.on_open = lambda label: svc.store.write_record("web", newer)
    fake.fail_open = "injected_failure"
    with pytest.raises(core.ServiceError):
        start(svc, home, "web")
    assert svc.store.read_record("web") == newer


def test_a_closed_hook_for_the_old_pane_during_a_launch_leaves_the_new_record(made, home) -> None:
    """The new record is written before its pane opens: the old pane's closed hook, arriving meanwhile, finds a record
    of another pane and neither marks it gone nor tells (the old record is not yet marked gone either)."""
    svc, fake = service(made, HOOK)
    old = {"cwd": "/srv", "command": ["old"], "token": "old1", "workspace_id": "ws1", "pane_id": "ws1:p50"}
    svc.store.write_record("web", old)
    fake.on_open = lambda label: svc.closed("ws1:p50")
    assert start(svc, home, "web") == 0
    record = svc.store.read_record("web")
    assert record["token"] != "old1" and "gone_at" not in record and record["pane_id"] in fake.table
    assert fake.notices == [] and fake.sidebar == []


def test_the_lane_a_service_runs_for(made, home, monkeypatch) -> None:
    """--lane-guard (a caller in a lane on another machine) is recorded, an older caller's --lane-allow ignored; a
    caller in a lane is that lane whatever --lane-guard says; a coordinator's service has none; a lane whose name is
    gone records the unnamed marker (moved from test_herdr_service)."""
    svc, fake = service(made)

    def begin(name: str, **extra: str) -> dict:
        args = argparse.Namespace(name=name, cwd=str(home / "project"), ready=None, timeout_s=5, respawn=None,
                                  workspace=None, command=["true"], **{"lane_guard": None, "lane_allow": None,
                                                                       **extra})
        assert svc.start(args) == 0
        return svc.store.read_record(name)

    assert begin("api", lane_guard="lane-x", lane_allow="merge")["lane"] == {"name": "lane-x"}
    monkeypatch.setenv("LOOMATIC_LANE", "lane-y")
    assert begin("db", lane_guard="other")["lane"] == {"name": "lane-y"}
    monkeypatch.delenv("LOOMATIC_LANE")
    assert "lane" not in begin("web")
    for index, marks in enumerate(({"LOOMATIC_LANE": "", "LOOMATIC_LANE_SHIMS": "/old/shims"},
                                   {"LOOMATIC_LANE": "", "LOOMATIC_LANE_GENERATION": "3"},
                                   {"LOOMATIC_LANE": "", "DOTFILES_LANE": "lane-y"})):
        with monkeypatch.context() as scoped:
            for key, value in marks.items():
                scoped.setenv(key, value)
            assert begin(f"un{index}")["lane"] == {"name": "(unnamed)"}


# restart ---------------------------------------------------------------------------------------------------------

def test_restart_stops_it_and_starts_again_with_the_recorded_spec_lane_and_pin(made, home, monkeypatch) -> None:
    svc, fake = service(made)
    monkeypatch.setenv("LOOMATIC_LANE", "lane-x")
    assert start(svc, home, "tunnel", "ssh", "-N", "box", ready="forward", respawn=30, workspace="other") == 0
    first = svc.store.read_record("tunnel")
    assert first["lane"] == {"name": "lane-x"}
    monkeypatch.delenv("LOOMATIC_LANE")
    assert svc.restart("tunnel", None) == 0
    second = svc.store.read_record("tunnel")
    assert first["pane_id"] not in fake.table and second["pane_id"] in fake.table
    assert second["token"] != first["token"]
    for key in ("cwd", "command", "ready", "timeout_s", "respawn", "workspace_id", "workspace_override", "lane"):
        assert second[key] == first[key], key
    # Restarted from another lane: the caller's lane; --workspace services unpins it.
    monkeypatch.setenv("LOOMATIC_LANE", "lane-y")
    assert svc.restart("tunnel", "services") == 0
    third = svc.store.read_record("tunnel")
    assert third["lane"] == {"name": "lane-y"} and "workspace_override" not in third
    assert fake.workspaces_by_id[third["workspace_id"]] == "services"
    with pytest.raises(core.ServiceError, match="ghost was not started by mux-service; start it with mux-service "
                                                "start"):
        svc.restart("ghost", None)


def test_restart_refuses_a_pinned_workspace_that_is_gone_before_stopping_and_takes_an_override(made, home) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web", workspace="other") == 0
    record = svc.store.read_record("web")
    del fake.workspaces_by_id["ws2"]
    with pytest.raises(core.ServiceError, match=r"web: workspace 'ws2' no longer exists; pass --workspace with a "
                                                r"current workspace ID or label$"):  # matched by either
        svc.restart("web", None)
    assert svc.store.read_record("web") == record and record["pane_id"] in fake.table  # nothing stopped
    assert svc.restart("web", "work") == 0
    record = svc.store.read_record("web")
    assert (record["workspace_id"], record["session_label"], record["workspace_override"]) == ("ws1", "work", True)


def test_a_service_from_a_callers_workspace_restarts_into_services(made, home) -> None:
    """The upgrade path: a record without a pin (a service an older start opened in the caller's workspace) moves to
    the services workspace on restart."""
    svc, fake = service(made)
    svc.store.write_record("web", {"cwd": str(home / "project"), "command": ["sleep", "60"], "token": "old1",
                                   "workspace_id": "ws1", "session_label": "work", "stopped_at": time.time()})
    assert svc.restart("web", None) == 0
    record = svc.store.read_record("web")
    assert fake.workspaces_by_id[record["workspace_id"]] == "services" and "workspace_override" not in record


# stop ------------------------------------------------------------------------------------------------------------

def test_stop_marks_interrupts_waits_closes_and_keeps_a_stopped_record(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web", "sleep", "60", ready="up") == 0
    pane = svc.store.read_record("web")["pane_id"]
    capsys.readouterr()
    assert svc.stop(["web", "other"]) == 1
    assert capsys.readouterr().out == f"web: stopped, pane {pane} closed\nother: not started by mux-service\n"
    assert ("send_keys", pane, "ctrl+c") in fake.calls and pane not in fake.table
    record = svc.store.read_record("web")
    assert record["stopped_at"] and record["command"] == ["sleep", "60"] and record["ready"] == "up"
    for key in ("pane_id", "runner_pid", "stopping_at", "gone_at", "health"):
        assert key not in record
    calls = list(fake.calls)
    assert svc.stop(["web"]) == 0 and capsys.readouterr().out == "web: already stopped\n"
    assert fake.calls == calls and svc.store.read_record("web") == record  # no provider call, nothing changed
    svc.list_services()
    assert capsys.readouterr().out == "web\tstopped\t-\tsleep 60\trestart: mux-service restart web\n"


def test_a_service_that_ignores_ctrl_c_is_reported_and_its_mark_cleared(made, home, capsys, monkeypatch) -> None:
    monkeypatch.setenv("MUX_SERVICE_STOP_S", "0.3")
    svc, fake = service(made)
    fake.stubborn = True
    assert start(svc, home, "web") == 0
    pane = svc.store.read_record("web")["pane_id"]
    capsys.readouterr()
    assert svc.stop(["web"]) == 1
    assert capsys.readouterr().out == f"web: still running in {pane} after Ctrl-C; inspect it (fake read {pane})\n"
    record = svc.store.read_record("web")
    assert "stopping_at" not in record and "stopped_at" not in record and pane in fake.table


def test_stop_never_signals_or_closes_a_pane_that_is_not_the_services(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web") == 0
    record = svc.store.read_record("web")
    pane = record["pane_id"]
    fake.table[pane].label = "someone-else"  # its ID now names another program's pane
    capsys.readouterr()
    svc.stop(["web"])
    assert ("send_keys", pane, "ctrl+c") not in fake.calls and ("close_pane", pane) not in fake.calls
    assert pane in fake.table


def test_a_moved_pane_is_followed_recorded_and_stopped_where_it_is(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web") == 0
    old = svc.store.read_record("web")["pane_id"]
    fake.procs[fake.move(old)] = fake.procs.pop(old)
    moved = panes(fake, "svc-web")[0]
    capsys.readouterr()
    svc.list_services()
    assert capsys.readouterr().out.startswith(f"web\trunning, not ready yet\t{moved}\t")
    assert svc.store.read_record("web")["pane_id"] == moved
    assert svc.stop(["web"]) == 0 and moved not in fake.table


def test_a_pane_without_a_recorded_runner_moved_during_the_stop_is_waited_on_and_closed_where_it_is(made, home,
                                                                                                  capsys) -> None:
    """A pane whose runner never recorded itself (an older Herdr pane) that herdr-layout moves while the stop waits
    after Ctrl-C: the wait asks whether the pane is busy at its new ID, and the stop closes it there."""
    svc, fake = service(made, begin=False)
    pane = fake.add_pane("svc-web", busy=True)
    svc.store.write_record("web", {"token": "tok1", "pane_id": pane, "workspace_id": "ws1", "cwd": "/srv",
                                   "command": ["serve"], "health": "up"})
    keys, moved = fake.send_keys, []

    def ctrl_c(pane: str, *sent: str) -> None:  # the pane moves; its command ends a moment later
        keys(pane, *sent)
        moved.append(fake.move(pane))
        threading.Timer(0.3, lambda: setattr(fake.table[moved[0]], "busy", False)).start()

    fake.send_keys = ctrl_c
    capsys.readouterr()
    assert svc.stop(["web"]) == 0, capsys.readouterr().out
    [now] = moved
    assert capsys.readouterr().out == f"web: stopped, pane {now} closed\n"
    assert ("pane_busy", now) in fake.calls and ("pane_busy", pane) not in fake.calls[fake.calls.index(
        ("send_keys", pane, "ctrl+c")):]
    assert ("close_pane", now) in fake.calls and now not in fake.table
    assert svc.store.read_record("web")["stopped_at"]

def test_a_stop_that_fails_clears_only_its_own_mark_and_keeps_a_newer_record(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "web") == 0
    pane = svc.store.read_record("web")["pane_id"]
    newer = {"cwd": "/srv", "command": ["new"], "token": "new1", "workspace_id": "ws1", "pane_id": "ws1:p77",
             "stopping_at": time.time()}

    close = fake.close_pane

    def replaced(pane: str) -> None:
        close(pane)
        svc.store.write_record("web", newer)

    fake.close_pane = replaced  # a newer start's record lands while this stop closes its pane
    capsys.readouterr()
    assert svc.stop(["web"]) == 1
    assert capsys.readouterr().out == ("web: its record changed during stop (a newer start?); run mux-service list; "
                                       "record kept\n")
    assert svc.store.read_record("web") == newer  # neither stopped nor its own mark cleared by this stop
    assert pane not in fake.table
    # A stop that fails clears its own mark only: a newer start's mark stays.
    svc.store.record_path("web").unlink()
    assert start(svc, home, "web") == 0
    fake.close_pane = close
    fake.stubborn = True

    def newer_lands(pane: str, *keys: str) -> None:
        svc.store.write_record("web", newer)

    fake.send_keys = newer_lands
    assert svc.stop(["web"]) == 1
    assert svc.store.read_record("web") == newer


# list and the pane-state hook ------------------------------------------------------------------------------------

def test_list_says_each_state_with_the_command_to_act_on_it(made, home, capsys) -> None:
    svc, fake = service(made)
    assert start(svc, home, "run1", "sleep", "60") == 0
    pane = svc.store.read_record("run1")["pane_id"]
    now = time.time()
    svc.store.write_record("idle", {"command": ["true"], "token": "t1", "pane_id": pane, "shell_pid": 1,
                                    "exit": {"code": 3, "at": now}, "health": "down"})
    svc.store.write_record("gone", {"command": ["true"], "token": "t2", "pane_id": "ws1:p99", "gone_at": now})
    svc.store.write_record("lost", {"command": ["true"], "token": "t3", "pane_id": "ws1:p98"})
    svc.store.write_record("away", {"command": ["true"], "token": "t4", "pane_id": "ws1:p97",
                                    "runner_pid": os.getpid(), "runner_started": mux_shared.pid_started(os.getpid())})
    fake.table[pane].label = "svc-idle"  # the idle service's pane
    fake.add_pane("svc-run1")
    capsys.readouterr()
    svc.list_services()
    rows = {line.split("\t")[0]: line.split("\t") for line in capsys.readouterr().out.splitlines()}
    assert rows["idle"][1].startswith("exited (code 3 at ") and rows["idle"][1].endswith(", shell idle)")
    assert rows["idle"][4] == "restart: mux-service restart idle; stop: mux-service stop idle"
    assert rows["gone"][1].startswith("gone (closed by hand at ")
    assert (rows["lost"][1], rows["lost"][2]) == ("gone", "ws1:p98")
    assert rows["away"][1] == (f"running, detached (Fake no longer finds pane ws1:p97; runner pid {os.getpid()} still "
                               "runs)")
    assert rows["away"][4] == f"stop: kill {os.getpid()} (its runner), then mux-service stop away"


@pytest.mark.parametrize("hook", [True, False], ids=["pane-state-hook", "without"])
def test_closed_records_a_gone_pane_once_and_needs_the_pane_state_hook(made, home, hook, capsys) -> None:
    svc, fake = service(made, *([HOOK] if hook else []))
    if not hook:
        fake.name = "rex"  # a provider without the hook, as the gap names it
    assert start(svc, home, "web") == 0
    record = svc.store.read_record("web")
    pane = record["pane_id"]
    fake.vanish(pane)
    if not hook:
        with pytest.raises(SystemExit) as refused:
            svc.main(["closed", pane, "--name", "web"])
        assert refused.value.code == mux_provider.EX_UNAVAILABLE == 69
        assert HOOK.flag in capsys.readouterr().err
        assert svc.store.read_record("web") == record
        return
    assert svc.main(["closed", pane, "--name", "web", "--token", "other"]) == 0  # another run's event
    assert "gone_at" not in svc.store.read_record("web")
    assert svc.main(["closed", pane]) == 0
    assert svc.store.read_record("web")["gone_at"]
    assert fake.notices == [("Service web: its pane closed", f"Pane {pane} closed while the service ran (closed by "
                             "hand, or its shell ended). Restart: mux-service restart web", "request", False, True)]
    assert svc.main(["closed", pane]) == 0 and len(fake.notices) == 1  # once
    # A pane still there (a stale event about a reused ID), a stop under way, an exit already told: quiet.
    svc.store.write_record("api", {"command": ["true"], "token": "a1", "pane_id": fake.add_pane("svc-api")})
    assert svc.main(["closed", svc.store.read_record("api")["pane_id"]]) == 0
    svc.store.write_record("db", {"command": ["true"], "token": "d1", "pane_id": "ws1:p90", "stopping_at": time.time()})
    svc.store.write_record("job", {"command": ["true"], "token": "j1", "pane_id": "ws1:p91",
                                   "exit": {"code": 0, "at": time.time()}})
    svc.main(["closed", "ws1:p90"])
    svc.main(["closed", "ws1:p91"])
    assert "gone_at" not in svc.store.read_record("api") and "gone_at" not in svc.store.read_record("db")
    assert svc.store.read_record("job")["gone_at"] and len(fake.notices) == 1


def test_the_lifecycle_routes_each_action_and_says_errors_as_prog_action(made, home, capsys) -> None:
    svc, fake = service(made)
    svc.store.write_record("svc", {"command": ["sleep", "5"], "token": "t", "stopped_at": time.time(),
                                   "cwd": str(home / "project")})
    assert svc.main(["stop", "svc"]) == 0 and "svc: already stopped" in capsys.readouterr().out
    assert svc.main(["restart", "nope"]) == 1
    assert capsys.readouterr().err == "mux-service restart: nope was not started by mux-service; start it with " \
                                      "mux-service start\n"
    with pytest.raises(SystemExit):
        svc.main(["start", "Bad_Name", "--cwd", "/tmp", "--", "true"])
    assert "the name must be lowercase kebab, at most 28 characters (the pane is svc-<name>)" in capsys.readouterr().err


# the runner ------------------------------------------------------------------------------------------------------

def record_run(svc: core.ServiceCore, fake: FakeProvider, name: str, **fields: Any) -> tuple[str, str]:
    """A started service's record, its pane this process's own (the runner runs here)."""
    pane = fake.add_pane(f"svc-{name}")
    fake.own = pane
    now = time.time()
    svc.store.write_record(name, {"backend": "fake", "pane_id": pane, "workspace_id": "ws1", "cwd": "/srv",
                                  "token": "tok1", "started_at": now, "run_started_at": now, "health": "starting",
                                  "ready": None, "timeout_s": 60, "respawn": None, **fields})
    return pane, "tok1"


def run_runner(svc: core.ServiceCore, name: str, token: str, *command: str) -> int:
    return runner.Runner(svc, name, token, list(command)).run()


def test_the_runner_prints_a_header_and_an_exit_line_and_leaves_a_login_shell(made, home, capfd, signals,
                                                                              no_exec) -> None:
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "once", command=["sh", "-c", "exit 3"])
    run_runner(svc, "once", token, "sh", "-c", "exit 3")
    lines = capfd.readouterr().out.splitlines()
    prefix = f"mux-service once ({token}): "
    assert all(line.startswith(prefix) for line in lines), lines
    lines = [line.removeprefix(prefix) for line in lines]
    assert lines[0].startswith("started ") and lines[0].endswith(" (run 1) in /srv")
    assert lines[1:] == ["command: sh -c 'exit 3'",
                         "restart policy: runs once, no respawn (start it again: mux-service restart once)",
                         "stop: mux-service stop once",
                         "exited with code 3; not run again (no --respawn; start it again: mux-service restart once)"]
    record = svc.store.read_record("once")
    assert (record["exit"]["code"], record["health"], record["shell_pid"]) == (3, "down", os.getpid())
    assert "runner_pid" not in record and "runner_started" not in record
    assert no_exec[0][:2] == ("/bin/sh", ["-sh"])  # the pane's login shell, its own PID recorded as the shell


def test_the_runner_finishes_in_one_lock_before_the_shell(made, home, signals, no_exec, monkeypatch) -> None:
    """The decision and shell_pid in one lock, so a stop landing right after it finds the shell (moved from
    test_mux_rex_service's RunnerFinishTest)."""
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "race", runner_pid=os.getpid())
    real = svc.store.locked
    entered = []

    def counting():
        entered.append(1)
        return real()

    monkeypatch.setattr(svc.store, "locked", counting)
    seen: list[dict] = []
    monkeypatch.setattr(os, "execv", lambda *_: seen.append(dict(svc.store.read_record("race") or {})))
    runner.Runner(svc, "race", token, ["true"]).finish(0)
    assert len(entered) == 1 and seen[0]["shell_pid"] == os.getpid() and "runner_pid" not in seen[0]
    assert not core.runner_alive(seen[0])


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_a_stopped_runner_ends_quietly_without_a_shell(made, home, signals, no_exec, status, monkeypatch) -> None:
    svc, fake = service(made, *([STATUS] if status else []))
    pane, token = record_run(svc, fake, "web", runner_pid=os.getpid(), stopping_at=time.time())
    order: list[str] = []
    real = runner.Notices.report

    def spy(self: runner.Notices, state: str, msg: str = "") -> None:
        order.append(f"{state}:{'stopped_at' in (svc.store.read_record('web') or {})}")
        real(self, state, msg)

    monkeypatch.setattr(runner.Notices, "report", spy)
    assert runner.Runner(svc, "web", token, ["true"]).finish(0) == 0
    record = svc.store.read_record("web")
    assert record["stopped_at"] and "runner_pid" not in record and "shell_pid" not in record
    assert no_exec == [] and fake.notices == []
    assert order == ["clear:False"]  # cleared before stopped_at, so stop closes the pane after it
    assert [row["state"] for row in fake.sidebar] == (["clear"] if status else [])
    # A run whose record is being stopped does not run at all, and an exit while stopping is quiet.
    pane, token = record_run(svc, fake, "api", stopping_at=time.time())
    assert run_runner(svc, "api", token, "true") == 0
    assert "exit" not in svc.store.read_record("api") and fake.notices == []


def test_a_lane_services_command_and_its_shell_keep_the_lanes_markers(made, home, capfd, signals, no_exec) -> None:
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "web", lane={"name": "lane-x"})
    run_runner(svc, "web", token, "sh", "-c", 'echo "lane=$LOOMATIC_LANE service=$LOOMATIC_LANE_SERVICE"; '
               'env | grep -c "^DOTFILES_LANE" || true')
    out = capfd.readouterr().out
    assert "lane=lane-x service=1" in out
    assert "\n0\n" in out  # its markers under the current names only, never a former one
    env = no_exec[0][2]
    assert (env.get("LOOMATIC_LANE"), env.get("LOOMATIC_LANE_SERVICE")) == ("lane-x", "1")


def test_finish_applies_the_lanes_markers_before_the_shell_even_without_a_run(made, home, signals, no_exec) -> None:
    """A lane service's login shell carries the lane's markers from the record, even when the runner's own
    environment lacks them (moved from test_mux_rex_service's RunnerFinishTest)."""
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "web", lane={"name": "lane-x"}, runner_pid=os.getpid())
    runner.Runner(svc, "web", token, ["true"]).finish(0)
    env = no_exec[0][2]
    assert (env.get("LOOMATIC_LANE"), env.get("LOOMATIC_LANE_SERVICE")) == ("lane-x", "1")


def test_exits_are_told_by_the_program_status_capability(made, home, capfd, signals, no_exec) -> None:
    svc, fake = service(made, STATUS)
    pane, token = record_run(svc, fake, "api", health="up")
    fake.table[pane].screen = "debug1: noise\nTraceback: port 8000 already in use\n"
    run_runner(svc, "api", token, "sh", "-c", "exit 3")
    states = [(row["state"], row["text"]) for row in fake.sidebar]
    assert states[-1][0] == "error" and states[-1][1].startswith("api exited with code 3 at ")
    assert states[-1][1].endswith(". Last output: Traceback: port 8000 already in use. Restart: mux-service restart api")
    assert [(title, here) for title, _, _, here, _ in fake.notices] == [("Service api", True)]  # beside it, on failure
    # A clean exit reports done, with no notice.
    pane, token = record_run(svc, fake, "ok", health="up")
    run_runner(svc, "ok", token, "true")
    assert fake.sidebar[-1]["state"] == "done" and len(fake.notices) == 1


def test_without_program_status_each_transition_is_a_notification(made, home, signals, no_exec) -> None:
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "tunnel", health="up")
    fake.table[pane].screen = "Traceback: port 8000 already in use\n"
    run_runner(svc, "tunnel", token, "sh", "-c", "exit 3")
    [(title, body, sound, here, whole)] = fake.notices
    # Uncut (whole), as herdr-service sent its notifications: the hint at the end is the next step.
    assert (title, sound, here, whole, fake.sidebar) == ("Service tunnel exited", "request", False, True, [])
    assert body.startswith("Exit code 3 at ")
    assert body.endswith(f"; pane {pane} is idle. Last output: Traceback: port 8000 already in use Restart: "
                         "mux-service restart tunnel")


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_respawn_backs_off_tells_once_and_never_gives_up(made, home, capfd, signals, no_exec, status,
                                                         monkeypatch) -> None:
    monkeypatch.setenv("MUX_SERVICE_BACKOFF_MAX_S", "0.4")
    svc, fake = service(made, *([STATUS] if status else []))
    runs = home / "runs"
    pane, token = record_run(svc, fake, "tunnel", respawn=0.1, health="up")
    script = f'echo run >> {runs}; n=$(wc -l < {runs}); [ "$n" -ge 6 ] && kill -INT $PPID; exit 255'
    run_runner(svc, "tunnel", token, "sh", "-c", script)
    record = svc.store.read_record("tunnel")
    assert len(runs.read_text().splitlines()) == 6 and record["fast_exits"] >= 5
    assert record["delay"] == 0.4 and "gave_up" not in record  # 0.1, 0.2, 0.4, then the cap
    out = capfd.readouterr().out
    assert "exited with code 255; runs again in 0.1 s (Ctrl-C stops it for good)" in out
    assert "exited with code 255; runs again in 0.4 s (Ctrl-C stops it for good)" in out
    if status:
        errors = [row["text"] for row in fake.sidebar if row["state"] == "error"]
        assert len(errors) == 1 and errors[0].startswith("tunnel is down: exit code 255 at ")
        assert "(exit 1); restarting in 0.1 s." in errors[0]
        assert len(fake.notices) == 1
    else:
        downs = [(title, body) for title, body, _, _, whole in fake.notices if "down" in title and whole]
        assert [title for title, _ in downs] == ["Service tunnel is down; restarting in 0.1 s"]  # once, not per exit
        assert "(exit 1)." in downs[0][1] and "It keeps respawning (backoff up to 0.4 s) and tells once it is back " \
                                              "up. Stop it: mux-service stop tunnel" in downs[0][1]


def test_the_delay_doubles_per_fast_exit_and_resets_after_a_long_run(made, home) -> None:
    svc, fake = service(made)
    data = {"respawn": 0.05, "run_started_at": time.time()}
    delays = []
    for long_run in (False, False, False, True, False):
        data["run_started_at"] = time.time() - (3600 if long_run else 0)
        outcome = svc.record_exit(data, 255, time.time(), interrupted=False, respawn=True)
        delays.append(outcome.delay)
    assert delays == [0.05, 0.1, 0.2, 0.05, 0.05]
    assert svc.respawn_delay({"respawn": 2, "fast_exits": 30}, True) == 300  # the cap
    assert svc.respawn_delay({"respawn": 500, "fast_exits": 3}, True) == 500


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_a_ctrl_c_by_hand_stops_it_for_good_even_when_the_command_exits_255(made, home, capfd, signals, no_exec,
                                                                           status) -> None:
    svc, fake = service(made, *([STATUS] if status else []))
    pane, token = record_run(svc, fake, "ssh", respawn=0.1, health="up")
    # The command traps the interrupt and exits 255, as ssh does; the runner got the same SIGINT (one group).
    run_runner(svc, "ssh", token, "sh", "-c", "kill -INT $PPID; sleep 0.2; exit 255")
    record = svc.store.read_record("ssh")
    assert (record["health"], record["exits"]) == ("interrupted", 1)
    assert "exited with code 255; not run again (interrupted by hand)" in capfd.readouterr().out
    if status:
        assert fake.sidebar[-1]["state"] == "idle" and "interrupted by hand" in fake.sidebar[-1]["text"]
        assert fake.notices == []
    else:
        assert [title for title, *_ in fake.notices] == ["Service ssh interrupted by hand"]


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_a_hangup_records_the_pane_gone_and_tells(made, home, signals, no_exec, status) -> None:
    svc, fake = service(made, *([STATUS] if status else []))
    pane, token = record_run(svc, fake, "web", health="up")
    run_runner(svc, "web", token, "sh", "-c", "kill -HUP $PPID; sleep 5")
    record = svc.store.read_record("web")
    assert record["gone_at"] and "shell_pid" not in record and no_exec == []
    if status:
        assert fake.sidebar[-1]["state"] == "error"
        assert fake.sidebar[-1]["text"].startswith("web terminated unexpectedly (pane closed by hand at ")
        assert [here for _, _, _, here, _ in fake.notices] == [True]
    else:
        assert fake.notices == [("Service web: its pane closed", f"Pane {pane} closed while the service ran (closed "
                                 "by hand, or its shell ended). Restart: mux-service restart web", "request", False,
                                 True)]


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_up_is_told_once_and_back_up_after_down(made, home, status) -> None:
    svc, fake = service(made, *([STATUS] if status else []))
    svc.store.write_record("web", {"token": "t1", "health": "starting", "cwd": "/srv", "command": ["x"]})
    runner.mark_up(svc, "web", "t1")
    runner.mark_up(svc, "web", "t1")  # already up: nothing
    svc.store.update("web", "t1", health="down", down_at=time.time())
    runner.mark_up(svc, "web", "t1")
    if status:
        assert [row["state"] for row in fake.sidebar] == ["idle", "done"]
        assert fake.sidebar[1]["text"].startswith("web is back up at ")
        assert fake.notices == []
    else:
        assert fake.sidebar == []
        [(title, body, _, _, whole)] = fake.notices  # the first up is no news; back up is
        assert whole
        assert title == "Service web is back up" and body.startswith("Up again at ")
        assert body.endswith(". Stop it: mux-service stop web")


def test_readiness_counts_only_the_services_own_lines_after_the_runs_marker(made, home) -> None:
    """Herdr's first match may show a line of the runner's own (its header carries the token) or of an earlier run:
    neither marks the service up (moved from test_herdr_service)."""
    svc, fake = service(made)
    svc.store.write_record("web", {"token": "tok1", "health": "starting", "ready": "policy", "timeout_s": 5,
                                   "cwd": "/srv", "command": ["x"]})
    screens = iter(["policy loaded (an earlier run)\nmux-service web (tok1): restart policy: runs once",
                    "mux-service web (tok1): run 1 (tok1.1.5)\nmux-service web (tok1): restart policy: runs once",
                    "mux-service web (tok1): run 1 (tok1.1.5)\nbooting\npolicy loaded"])
    seen: list[str] = []
    asked: list[int] = []

    def output(lines: int) -> str:
        assert svc.store.read_record("web")["health"] == "starting"
        asked.append(lines)
        seen.append(next(screens, ""))
        return seen[-1]

    runner.watch_up(svc, "web", "tok1", output, svc.store.read_record("web"), "tok1.1.5", threading.Event())
    assert svc.store.read_record("web")["health"] == "up" and len(seen) == 3
    # Each poll asks for a bounded tail (herdr pane read --lines documents no maximum), as an older herdr-service did.
    assert asked == [200, 200, 200]
    # A stopped record ends the watch without reading anything.
    svc.store.write_record("api", {"token": "t2", "health": "starting", "ready": "x", "timeout_s": 5,
                                   "stopped_at": time.time()})
    runner.watch_up(svc, "api", "t2", lambda lines: pytest.fail("read a stopped service"),
                    svc.store.read_record("api"), "t2.1.1", threading.Event())


def test_the_runner_reads_only_its_own_pane_where_it_is_now(made, home) -> None:
    """A pane ID another program's pane took over is never read (Herdr reuses IDs); a moved pane is read at its new
    ID (moved from test_herdr_service's readiness-watcher cases)."""
    svc, fake = service(made)
    pane, token = record_run(svc, fake, "web")
    fake.table[pane].screen = "mine\n"
    reader = runner.Runner(svc, "web", token, ["x"])
    assert reader.output(10) == "mine"
    fake.table[pane].label = "someone-else"
    fake.table[pane].screen = "foreign policy line\n"
    assert reader.output(10) == ""
    fake.table[pane].label = "svc-web"
    moved = fake.move(pane)
    fake.table[moved].screen = "moved policy line\n"
    assert reader.output(10) == "moved policy line"
    assert svc.store.read_record("web")["pane_id"] == moved  # recorded where it is now


# the runner's identity (moved from test_mux_rex_service's RunnerIdentityTest) ------------------------------------

def test_an_older_panes_shell_that_ended_with_its_pane_is_gone_and_one_unverifiable_in_a_live_pane_is_refused(
        made, home) -> None:
    """An older Herdr pane's recorded shell (pane_shell) whose start time cannot be read: its pane closing between the
    provider's answer and `ps` is a pane that is gone, as herdr-service's shell_identity said; while the pane lives
    it is still refused, never guessed."""
    svc, fake = service(made)
    shell = subprocess.Popen(["true"])
    shell.wait()  # a PID ps no longer knows
    pane = fake.add_pane("svc-web")
    data = {"token": "t1", "pane_id": pane, "workspace_id": "ws1", "pane_shell": [shell.pid, "Sun Jan  1 00:00:00 2023"]}
    with pytest.raises(core.ServiceError, match=f"cannot verify shell identity for {pane}"):
        svc.where_now("web", dict(data))
    locate = fake.locate

    def closing(ids: Mapping[str, Any], label: str) -> Any:
        found = locate(ids, label)
        fake.vanish(pane)  # the pane closes right after the provider found it
        return found

    fake.locate = closing
    try:
        assert svc.where_now("web", dict(data)) is None
    except core.ServiceError as error:
        pytest.fail(f"a pane that closed is gone, not unverifiable: {error}")

def test_runner_identity_tolerates_clock_drift_and_falls_back_to_the_string(monkeypatch) -> None:
    base = "Mon Dec  7 02:00:10 2026"
    monkeypatch.setattr(mux_shared, "pid_identity", lambda pid: (True, base))
    assert core.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:08 2026"})
    assert core.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:12 2026"})
    assert not core.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:07 2026"})
    assert not core.runner_alive({"runner_pid": 42, "runner_started": "Mon Dec  7 02:00:13 2026"})
    assert not core.runner_alive({"runner_pid": 42, "runner_started": "not-a-date"})
    monkeypatch.setattr(mux_shared, "pid_identity", lambda pid: (True, "weird-format"))
    assert core.runner_alive({"runner_pid": 42, "runner_started": "weird-format"})
    assert not core.runner_alive({"runner_pid": 42, "runner_started": "other-format"})
    assert not core.runner_alive({"runner_pid": 42, "shell_pid": 7})  # the runner exec'd the shell


def test_a_zombie_runner_counts_as_dead(monkeypatch) -> None:
    zombie = subprocess.Popen([sys.executable, "-c", "pass"])
    try:
        deadline = time.monotonic() + 5.0
        while time.monotonic() < deadline:
            out = subprocess.run(["ps", "-o", "stat=", "-p", str(zombie.pid)], capture_output=True, text=True).stdout
            if out.strip().startswith("Z"):
                break
            time.sleep(0.02)
        assert mux_shared.pid_identity(zombie.pid) == (False, "")
        assert not core.runner_alive({"runner_pid": zombie.pid})
    finally:
        zombie.wait()
    fake = subprocess.CompletedProcess(["ps"], 0, stdout="Z+   Mon Dec  7 02:00:10 2026\n", stderr="")
    monkeypatch.setattr(mux_shared, "pid_alive", lambda pid: True)
    monkeypatch.setattr(mux_shared.subprocess, "run", lambda *a, **k: fake)
    assert mux_shared.pid_identity(99999) == (False, "")
    assert not core.runner_alive({"runner_pid": 99999})


@pytest.mark.parametrize("error", [OSError("ps missing"), subprocess.TimeoutExpired(["ps"], 10)],
                         ids=["oserror", "timeout"])
def test_a_ps_failure_conservatively_counts_as_alive(error: Exception, monkeypatch) -> None:
    monkeypatch.setattr(mux_shared, "pid_alive", lambda pid: True)

    def fail(*_: object, **__: object) -> None:
        raise error

    monkeypatch.setattr(mux_shared.subprocess, "run", fail)
    assert mux_shared.pid_identity(99999) == (True, "")
    assert core.runner_alive({"runner_pid": 99999, "runner_started": "Mon Dec  7 02:00:10 2026"})
    assert core.runner_alive({"runner_pid": 99999, "started_at": 1.0})


# --machine -------------------------------------------------------------------------------------------------------

def test_machine_routes_through_the_providers_saved_machines(made, home) -> None:
    svc, fake = service(made)
    fake.hosts = [mux_provider.Host("fake", "Box2", "h1", True, "me@box", None),
                  mux_provider.Host("fake", "off", "h2", False, "me@off", None),
                  mux_provider.Host("fake", "lan", "h3", True, None,
                                    "no ssh:// endpoint to drive it over SSH (endpoints: tcp://10.0.0.2:7000)")]
    assert svc.machine_route("box2") == ("me@box", ["MUX_SERVICE_MACHINE=Box2"])  # its label, any case
    assert svc.machine_route("h1")[0] == "me@box"  # or its ID
    with pytest.raises(core.ServiceError, match=r"no saved machine 'nowhere' \(fake hosts\)"):
        svc.machine_route("nowhere")
    with pytest.raises(core.ServiceError, match="the saved machine off is disabled"):
        svc.machine_route("off")
    with pytest.raises(core.ServiceError, match=r"the saved machine lan has no usable ssh:// endpoint "
                                                r"\(tcp://10\.0\.0\.2:7000\): mux-service --machine runs over SSH"):
        svc.machine_route("lan")
    remote = core.ServiceCore(fake, core.Entry(**{**ENTRY.__dict__, "remote_backend": True}))
    assert remote.machine_route("box2")[1] == ["MUX_BACKEND=fake", "MUX_SERVICE_MACHINE=Box2"]


# The scenarios the Rex and Herdr service suites ran end to end (test_mux_rex_service, test_herdr_service), once ------

def test_a_running_service_is_listed_with_its_stop_and_a_start_outside_any_pane_opens_in_services(made, home,
                                                                                                  capsys) -> None:
    svc, fake = service(made)
    fake.own = None  # outside a terminal of the provider: the default needs no caller's workspace
    assert start(svc, home, "web", "sh", "-c", "exec sleep 600", ready="up") == 0
    record = svc.store.read_record("web")
    assert record["session_label"] == "services" and "own_workspace" not in [call[0] for call in fake.calls]
    capsys.readouterr()
    svc.list_services()
    assert capsys.readouterr().out == (f"web\trunning\t{record['pane_id']}\tsh -c 'exec sleep 600'\tstop: mux-service "
                                       "stop web\n")


def test_every_action_checks_the_name_and_one_operation_per_name_runs_at_a_time(made, home, capsys) -> None:
    """A name that is not lowercase kebab is a usage error on every action (`stop ../escape` never reaches a file
    beside the records); start, stop and restart of one name take its operation lock, another name is not held up."""
    svc, fake = service(made)
    outside = svc.store.record_dir().parent / "escape.json"
    outside.parent.mkdir(parents=True, exist_ok=True)
    outside.write_text(json.dumps({"pane_id": "ws1:p99", "gone_at": 1.0, "token": "t", "cwd": "/tmp",
                                   "command": ["true"]}))
    calls = list(fake.calls)
    for args in (["stop", "../escape"], ["stop", "ok", "../escape"], ["restart", "../escape"],
                 ["start", "../escape", "--cwd", str(home / "project"), "--", "true"],
                 ["run", "../escape", "--token", "t", "--", "true"]):
        with pytest.raises(SystemExit) as refused:
            svc.main(args)
        assert refused.value.code == 2, args
        assert "the name must be lowercase kebab" in capsys.readouterr().err
    with pytest.raises(SystemExit) as refused:
        svc.main(["start", "x", "--cwd", str(home / "project"), "--respawn", "0", "--", "true"])
    assert refused.value.code == 2
    assert outside.exists() and fake.calls == calls
    assert start(svc, home, "web") == 0
    with open(svc.store.record_dir() / ".web.operation.lock", "a") as held:
        fcntl.flock(held, fcntl.LOCK_EX)
        for args in (["stop", "web"], ["restart", "web"], ["start", "web", "--cwd", str(home / "project"), "--",
                                                           "true"]):
            capsys.readouterr()
            assert svc.main(args) == 1, args
            out = capsys.readouterr()
            assert "web: another start, stop or restart is in progress" in out.out + out.err
        assert start(svc, home, "api") == 0  # another name
        assert svc.stop(["api"]) == 0
    assert svc.state_of("web", svc.store.read_record("web"))[0].startswith("running")


def test_concurrent_starts_open_exactly_one_services_workspace(made, home) -> None:
    svc, fake = service(made)
    opened = fake.open_workspace

    def slow(*args: Any, **kwargs: Any) -> Any:
        time.sleep(0.25)  # the second start comes while the first opens the workspace
        return opened(*args, **kwargs)

    fake.open_workspace = slow  # type: ignore[method-assign]
    results: list[int | BaseException] = []

    def begin(name: str) -> None:
        try:
            results.append(start(svc, home, name, "sh", "-c", "exec sleep 600"))
        except BaseException as error:  # noqa: BLE001 - reported below
            results.append(error)

    threads = [threading.Thread(target=begin, args=(name,)) for name in ("alpha", "beta")]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join(30)
    assert results == [0, 0]
    services = [key for key, label in fake.workspaces_by_id.items() if label == "services"]
    assert len(services) == 1
    assert [call[0] for call in fake.calls if call[0] in ("open_workspace", "open_pane")] == ["open_workspace",
                                                                                              "open_pane"]
    for name in ("alpha", "beta"):
        record = svc.store.read_record(name)
        assert (record["workspace_id"], record["session_label"]) == (services[0], "services")


def test_a_services_workspace_closed_by_hand_is_opened_again_and_an_empty_one_is_reused(made, home) -> None:
    svc, fake = service(made)
    assert start(svc, home, "first") == 0
    old = svc.store.read_record("first")["workspace_id"]
    assert svc.stop(["first"]) == 0
    del fake.workspaces_by_id[old]  # the user closed the services workspace
    assert start(svc, home, "second") == 0
    new = svc.store.read_record("second")["workspace_id"]
    assert fake.workspaces_by_id[new] == "services"
    assert [call[0] for call in fake.calls if call[0] == "open_workspace"] == ["open_workspace"] * 2  # opened again
    assert list(fake.workspaces_by_id.values()).count("services") == 1
    # A services workspace with no pane left is reused, never duplicated.
    svc2, fake2 = service(made)
    fake2.workspaces_by_id["ws77"] = "services"
    assert start(svc2, home, "reused") == 0
    assert [call for call in fake2.calls if call[0] == "open_workspace"] == []
    assert ("open_pane", "ws77", "svc-reused") in fake2.calls
    assert svc2.store.read_record("reused")["workspace_id"] == "ws77"


def live_process() -> tuple[subprocess.Popen[bytes], str]:
    """An unrelated process (its own group) and its start time as the runner records one."""
    proc = subprocess.Popen(["sleep", "600"], start_new_session=True)
    return proc, mux_shared.pid_started(proc.pid)


def test_stop_and_start_refuse_while_the_runner_lives_and_its_pane_cannot_be_found(made, home, capsys) -> None:
    """The runner is alive (its pid and start time) but the provider no longer finds its pane: stop keeps the
    record and says how to recover, start refuses to write over it; once the pane is found again it stops."""
    svc, fake = service(made)
    proc, started = live_process()
    try:
        assert start(svc, home, "alive") == 0
        record = svc.store.read_record("alive")
        pane = record["pane_id"]
        svc.store.update("alive", record["token"], runner_pid=proc.pid, runner_started=started)
        hidden = fake.table.pop(pane)
        capsys.readouterr()
        assert svc.stop(["alive"]) == 1
        out = capsys.readouterr().out
        assert "is still alive" in out and "record kept" in out
        assert f"confirm/kill pid {proc.pid}" in out and str(svc.store.record_path("alive")) in out
        kept = svc.store.read_record("alive")
        assert kept is not None and "stopping_at" not in kept
        with pytest.raises(core.ServiceError, match=f"runner pid {proc.pid} still alive"):
            start(svc, home, "alive")
        fake.table[pane] = hidden
        svc.store.update("alive", record["token"], runner_pid=None, runner_started=None)
        assert svc.stop(["alive"]) == 0
        assert svc.store.read_record("alive")["stopped_at"]
    finally:
        proc.kill()
        proc.wait()


def test_a_reused_or_older_runner_pid_never_blocks_stop_and_never_signals_its_process(made, home, capsys) -> None:
    """A record whose runner pid now names another process (another start time; for an older record without one, a
    process started after the service) is stopped without touching that process, and never blocks a start; one whose
    pid and start time still match is refused with the record's path and the recovery hint."""
    svc, fake = service(made)
    proc, started = live_process()
    try:
        began = calendar.timegm(time.strptime(started, "%a %b %d %H:%M:%S %Y"))
        base = {"cwd": "/srv", "command": ["sleep", "600"], "workspace_id": "ws1", "runner_pid": proc.pid}
        svc.store.write_record("reused", {**base, "token": "t1", "pane_id": "ws1:p91",
                                          "runner_started": "Thu Jan  1 00:00:00 1970"})
        assert svc.stop(["reused"]) == 0 and svc.store.read_record("reused")["stopped_at"]
        svc.store.write_record("same", {**base, "token": "t2", "pane_id": "ws1:p92", "runner_started": started})
        assert svc.stop(["same"]) == 1 and "stopped_at" not in svc.store.read_record("same")
        svc.store.write_record("legacy-reused", {**base, "token": "t3", "pane_id": "ws1:p93",
                                                 "started_at": began - 3600, "run_started_at": began - 3600})
        assert svc.stop(["legacy-reused"]) == 0
        svc.store.write_record("legacy-start", {**base, "token": "t4", "pane_id": "ws1:p94",
                                                "started_at": began - 3600})
        assert start(svc, home, "legacy-start") == 0  # not blocked by the reused pid
        svc.store.write_record("legacy-live", {**base, "token": "t5", "pane_id": "ws1:p95", "started_at": began})
        capsys.readouterr()
        assert svc.stop(["legacy-live"]) == 1
        out = capsys.readouterr().out
        assert str(svc.store.record_path("legacy-live")) in out and f"confirm/kill pid {proc.pid}" in out
        assert "remove" in out and svc.store.read_record("legacy-live")
        assert proc.poll() is None  # never signalled
    finally:
        proc.kill()
        proc.wait()


def test_stop_reads_the_record_first_and_skips_what_it_says_is_over(made, home, capsys) -> None:
    """A pane closed by hand: stopped with no provider call. Stopped with its pane still open: closed with no Ctrl-C;
    with its pane gone: nothing closed. Exited, its shell idle: closed with no Ctrl-C."""
    svc, fake = service(made)
    base = {"cwd": "/srv", "command": ["sleep", "600"], "workspace_id": "ws1"}
    svc.store.write_record("done-gone", {**base, "token": "t1", "pane_id": "ws1:p92", "gone_at": time.time() - 5})
    calls = list(fake.calls)
    assert svc.stop(["done-gone"]) == 0
    assert fake.calls == calls and svc.store.read_record("done-gone")["stopped_at"]
    left = fake.add_pane("svc-stopped-open")
    svc.store.write_record("stopped-open", {**base, "token": "t2", "pane_id": left, "stopped_at": time.time() - 5})
    assert svc.stop(["stopped-open"]) == 0
    assert left not in fake.table and ("send_keys", left, "ctrl+c") not in fake.calls
    svc.store.write_record("stopped-closed", {**base, "token": "t3", "pane_id": "ws1:p93",
                                              "stopped_at": time.time() - 5})
    before = len(fake.calls)
    assert svc.stop(["stopped-closed"]) == 0
    assert [call for call in fake.calls[before:] if call[0] in ("send_keys", "close_pane")] == []
    idle = fake.add_pane("svc-exited")
    svc.store.write_record("exited", {**base, "token": "t4", "pane_id": idle, "shell_pid": 1,
                                      "exit": {"code": 0, "at": time.time()}})
    assert svc.stop(["exited"]) == 0
    assert idle not in fake.table and ("send_keys", idle, "ctrl+c") not in fake.calls


def test_the_runner_names_a_signal_in_its_exit_line_and_says_a_stop(made, home, capfd, signals, no_exec) -> None:
    svc, fake = service(made)
    runs = home / "runs"
    pane, token = record_run(svc, fake, "quiet", respawn=0.1, health="up")
    script = f'echo r >> {runs}; [ "$(wc -l < {runs})" -ge 2 ] && {{ sleep 0.6; exit 0; }}; kill -TERM $$'

    def stop_the_second_run() -> None:
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            if runs.exists() and len(runs.read_text().splitlines()) >= 2:
                svc.store.update("quiet", token, stopping_at=time.time())  # what `stop` marks first
                return
            time.sleep(0.02)

    threading.Thread(target=stop_the_second_run, daemon=True).start()
    run_runner(svc, "quiet", token, "sh", "-c", script)
    prefix = f"mux-service quiet ({token}): "
    lines = [line.removeprefix(prefix) for line in capfd.readouterr().out.splitlines() if line.startswith(prefix)]
    assert re.match(r"^restart policy: respawns 0.1 s after each exit \(doubling up to [0-9.]+ s while it exits "
                    r"within [0-9.]+ s\); a Ctrl-C by hand ends it$", lines[2]), lines
    assert re.match(r"^exited with code 143 \(SIGTERM\); runs again in [0-9.]+ s \(Ctrl-C stops it for good\)$",
                    lines[4]), lines
    assert re.match(r"^started .* \(run 2\) in /srv$", lines[5]), lines
    assert lines[-1] == "exited with code 0; not run again (stopped by mux-service stop)", lines


SSH = ('#!/bin/sh\nfor last; do :; done\necho "ssh $*" >> "$FAKE_SSH_LOG"\n'
       '[ -n "$FAKE_SSH_DOWN" ] && { echo "ssh: connect to host box: Connection refused" >&2; exit 255; }\n'
       'echo "remote ran: $last"\n')


@pytest.mark.parametrize("remote_backend", [True, False], ids=["mux-service", "herdr-service"])
def test_machine_runs_the_whole_command_there_over_ssh(made, home, capfd, monkeypatch, remote_backend) -> None:
    """--machine runs the same command on that machine's own mux-service, over SSH (its login zsh): every --machine
    dropped, however abbreviated (no second hop), from a lane its name as --lane-guard on start and restart only;
    nothing opens here. mux-service names the provider there (MUX_BACKEND); herdr-service is Herdr's own."""
    (home / "bin").mkdir()
    (home / "bin/ssh").write_text(SSH)
    (home / "bin/ssh").chmod(0o755)
    monkeypatch.setenv("PATH", f"{home / 'bin'}{os.pathsep}{os.environ['PATH']}")
    monkeypatch.setenv("FAKE_SSH_LOG", str(home / "ssh.log"))
    fake = RunningFake()
    made.append(fake)
    fake.hosts = [mux_provider.Host("fake", "Box2", "h1", True, "me@box", None)]
    svc = core.ServiceCore(fake, core.Entry(**{**ENTRY.__dict__, "remote_backend": remote_backend}))
    env = "env MUX_BACKEND=fake MUX_SERVICE_MACHINE=Box2" if remote_backend else "env MUX_SERVICE_MACHINE=Box2"

    def remote(*argv: str, code: int = 0) -> str:
        capfd.readouterr()
        assert svc.main(list(argv)) == code
        return capfd.readouterr().out.strip()

    assert remote("start", "web", "--machine", "box2", "--cwd", "~/src/app", "--ready", "Listening on", "--", "npm",
                  "run", "dev") == (f"remote ran: zsh -lc '{env} mux-service start web --cwd '\"'\"'~/src/app'\"'\"' "
                                    "--ready '\"'\"'Listening on'\"'\"' -- npm run dev'")
    assert (home / "ssh.log").read_text().startswith(
        "ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=4 "
        "-o ControlMaster=no -o ControlPath=none me@box ")
    assert [call for call in fake.calls if call[0] != "notify"] == [] and svc.store.read_record("web") is None
    for argv, sent in ((("list", "--machine", "box2"), "list"),
                       (("stop", "web", "api", "--machine", "box2"), "stop web api"),
                       (("restart", "web", "--m", "box2"), "restart web"),
                       (("start", "web", "--cwd", "/tmp", "--workspace", "w5", "--machine", "box2", "--", "echo",
                         "hi"), "start web --cwd /tmp --workspace w5 -- echo hi"),
                       (("start", "web", "--cwd", "/tmp", "--mac=box2", "--", "echo", "hi"),
                        "start web --cwd /tmp -- echo hi"),
                       (("start", "web", "--cwd", "/tmp", "--m", "box3", "--machine", "box2", "--", "echo", "hi"),
                        "start web --cwd /tmp -- echo hi")):
        assert remote(*argv) == f"remote ran: zsh -lc '{env} mux-service {sent}'", argv
    monkeypatch.setenv("LOOMATIC_LANE", "lane-x")
    started = remote("start", "web", "--machine", "box2", "--cwd", "/srv", "--", "npm", "run", "dev")
    assert started.endswith("mux-service start web --cwd /srv --lane-guard=lane-x -- npm run dev'")
    restarted = remote("restart", "web", "--machine", "box2")
    assert restarted.endswith("mux-service restart web --lane-guard=lane-x'")
    assert "--lane-allow" not in started + restarted
    assert remote("list", "--machine", "box2").endswith("mux-service list'")  # not on list
    monkeypatch.delenv("LOOMATIC_LANE")
    monkeypatch.setenv("LOOMATIC_LANE_SHIMS", "/old/shims")  # a lane whose name is gone: the unnamed marker
    assert "'\"'\"'--lane-guard=(unnamed)'\"'\"' -- npm run dev'" in remote("start", "web", "--machine", "box2",
                                                                          "--cwd", "/srv", "--", "npm", "run", "dev")
    monkeypatch.delenv("LOOMATIC_LANE_SHIMS")
    monkeypatch.setenv("FAKE_SSH_DOWN", "1")
    assert svc.main(["stop", "web", "--machine", "box2"]) == 255
    monkeypatch.delenv("FAKE_SSH_DOWN")
    capfd.readouterr()
    assert svc.main(["list", "--machine", "nowhere"]) == 1
    assert "no saved machine 'nowhere'" in capfd.readouterr().err
    with pytest.raises(SystemExit) as refused:  # a bad name is refused here, before anything goes to the machine
        svc.main(["stop", "../escape", "--machine", "box2"])
    assert refused.value.code == 2


def test_on_the_machine_the_hints_name_it_and_a_forwarded_lane_is_kept(made, home, capsys, monkeypatch) -> None:
    """What --machine runs there: every hint names `--machine <it>`, and --lane-guard is the lane the service runs
    for (an older caller's --lane-allow ignored)."""
    monkeypatch.setenv("MUX_SERVICE_MACHINE", "box2")
    svc, fake = service(made)
    assert start(svc, home, "web") == 0
    assert "stop with: mux-service stop web --machine box2" in capsys.readouterr().out
    with pytest.raises(core.ServiceError, match="restart it: mux-service restart web --machine box2"):
        start(svc, home, "web")
    svc.list_services()
    assert "\tstop: mux-service stop web --machine box2" in capsys.readouterr().out
    assert svc.main(["restart", "web", "--lane-guard=lane-x", "--lane-allow=merge"]) == 0
    assert svc.store.read_record("web")["lane"] == {"name": "lane-x"}
    assert svc.stop(["web"]) == 0
    capsys.readouterr()
    svc.list_services()
    assert "\trestart: mux-service restart web --machine box2" in capsys.readouterr().out


@pytest.mark.parametrize("name", ["rex", "herdr"])
def test_machine_refusals_name_the_providers_saved_machines(made, home, monkeypatch, name) -> None:
    """The kind of saved machine and how one is added, in the provider's own words (HOST_HINTS, HOST_KINDS)."""
    svc, fake = service(made)
    monkeypatch.setattr(fake, "name", name)
    fake.hosts = [mux_provider.Host(name, "off", "h2", False, "me@off", None)]
    unknown = {"rex": "no Rex host 'nowhere' (rex hosts); adding one is the user's: rex hosts add nowhere "
                      "ssh://USER@HOST",
               "herdr": "no saved Herdr machine 'nowhere' (herdr machine list); saving one is the user's: herdr "
                        "machine add <ssh-target> --label nowhere"}[name]
    with pytest.raises(core.ServiceError) as refused:
        svc.machine_route("nowhere")
    assert str(refused.value) == unknown
    with pytest.raises(core.ServiceError, match=f"the {mux_shared.HOST_KINDS[name]} off is disabled"):
        svc.machine_route("off")


def test_the_knobs_are_the_neutral_mux_service_names(made, home, monkeypatch) -> None:
    monkeypatch.setenv("MUX_SERVICE_STOP_S", "3")
    monkeypatch.setenv("MUX_SERVICE_FAST_S", "9")
    svc, fake = service(made)
    assert (svc.knob("STOP_S"), svc.knob("FAST_S")) == (3.0, 9.0)
    assert {key: value for key, value in svc.runner_env().items() if key in ("MUX_SERVICE_STOP_S",
                                                                             "MUX_SERVICE_FAST_S")} == {
        "MUX_SERVICE_STOP_S": "3", "MUX_SERVICE_FAST_S": "9"}


def test_session_is_workspace_s_other_name_on_start_and_restart(made, home, capsys) -> None:
    """--session (Rex's word) is --workspace on start and restart: a named one pins, `services` is the default."""
    svc, fake = service(made)
    assert svc.main(["start", "pinned", "--cwd", str(home / "project"), "--session", "other", "--", "sleep", "60"]) == 0
    record = svc.store.read_record("pinned")
    assert (record["workspace_id"], record["session_label"], record["workspace_override"]) == ("ws2", "other", True)
    assert svc.main(["restart", "pinned", "--session", "services"]) == 0
    record = svc.store.read_record("pinned")
    assert fake.workspaces_by_id[record["workspace_id"]] == "services" and "workspace_override" not in record
