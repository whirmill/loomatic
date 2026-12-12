#!/usr/bin/env python3
"""Parameterised mux-service conformance suite over both Herdr and Rex fakes (issue #1).

Runs the exact same scenarios through mux/bin/mux-service with mux_shared.seam_env("mux-service", backend, ...)
against both backends' fakes, plus direct ServiceCore lifecycle tests:
- start -> list -> restart (stops old pane/block and opens a new one) -> list -> stop -> list -> idempotent stop
- start refuses invalid --cwd and invalid --ready before creating any pane/block or record
- restart of an unrecorded service is refused
- `mux-service closed` follows Capability.PANE_STATE_HOOK (docs/mux.md):
  - on Rex (lacks pane-state-hook): exits 69 naming the gap, leaves record unchanged
  - on Herdr (has pane-state-hook): exits 0, records gone_at for a closed pane and surfaces it in `list`
- ServiceCore routes start/restart/stop/list/closed through a minimal Backend subclass
"""
from __future__ import annotations

import argparse
import io
import json
import os
import shutil
import subprocess
import sys
from collections.abc import Iterator
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest import mock

import pytest

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
MUX_LIB = ROOT / "mux/lib"
SCRIPTS = ROOT / "scripts"
HERDR_BIN = ROOT / "herdr/bin"
SERVICE_LAUNCHER = ROOT / "mux/bin/mux-service"
for _entry in (MUX_LIB, SCRIPTS):
    if str(_entry) not in sys.path:
        sys.path.insert(0, str(_entry))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_SHELL, write_fakes  # noqa: E402
from gate_python import system_path  # noqa: E402
from mux_service import core as service_core  # noqa: E402
from mux_shared import BACKEND_NAMES, EX_UNAVAILABLE, Capability, has_capability, seam, seam_env  # noqa: E402
from test_herdr_service import (  # noqa: E402
    FAKE_HERDR as FAKE_HERDR_SERVICE,
    FAKE_LANE as FAKE_HERDR_LANE,
    FAKE_LOGIN_SHELL,
    FAKE_PS,
)
from test_mux_rex_service import FAKE_REX as FAKE_REX_SERVICE  # noqa: E402

REX_SESSION = "session:01-svc-conf"
REX_CALLER = "block:00-caller"
HERDR_CALLER = "w1:p0"


@pytest.fixture(scope="module", autouse=True)
def _install_hygiene() -> None:
    hygiene.install()


class ServiceHarness:
    """Unified mux-service test driver over either backend's fake via mux/bin/mux-service and seam_env."""

    def __init__(self, backend: str, tmp: Path) -> None:
        self.backend = backend
        self.tmp = tmp
        self.bin_dir = tmp / "bin"
        self.state_home = tmp / "state"
        self.home = tmp / "home"
        self.home.mkdir()
        self.cwd = tmp / "service-dir"
        self.cwd.mkdir()
        self.record_dir = self.state_home.joinpath(*seam("mux-service", backend).records)

        self.state_file = tmp / f"{backend}-svc-state.json"
        self.log_file = tmp / f"{backend}-svc-calls.log"
        self.log_file.touch()

        if backend == "rex":
            write_fakes(self.bin_dir, {"rex": FAKE_REX_SERVICE, "fake-shell": FAKE_SHELL})
            self.state_file.write_text(json.dumps({
                "session": REX_SESSION,
                "sessions": [{"session_id": REX_SESSION, "label": "work"}],
                "serial": 0,
                "windows": [],
                "blocks": {},
                "pids": [],
                "dir": str(tmp),
                "log": str(self.log_file),
            }), encoding="utf-8")
        else:
            write_fakes(
                self.bin_dir,
                {"herdr": FAKE_HERDR_SERVICE, "herdr-lane": FAKE_HERDR_LANE,
                 "ps": FAKE_PS, "login-shell": FAKE_LOGIN_SHELL},
            )
            self.state_file.write_text(json.dumps({
                "workspaces": [{"workspace_id": "w1", "label": "work"}],
                "panes": {},
                "created": [],
            }), encoding="utf-8")

    def env(self, **extra: str) -> dict[str, str]:
        base = {
            "PATH": system_path(),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(self.state_home),
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
            "MUX_NOTICE_TTY": "none",
            "MUX_SERVICE_STOP_S": "0.5",
            "MUX_SERVICE_POLL_S": "0.05",
            "MUX_SERVICE_FAST_S": "60",
            **hygiene.env(),
        }
        built = seam_env("mux-service", self.backend, self.bin_dir, base, commands_dir=HERDR_BIN)
        if self.backend == "rex":
            built.update({
                "REX_BLOCK": REX_CALLER,
                "SHELL": str(self.bin_dir / "fake-shell"),
                "FAKE_REX_STATE": str(self.state_file),
                "FAKE_REX_REQUIRE_AUTOSTART": "1",
            })
        else:
            built.update({
                "HERDR_PANE_ID": HERDR_CALLER,
                "HERDR_ENV": "1",
                "FAKE_STATE": str(self.state_file),
                "FAKE_LOG": str(self.log_file),
                "HERDR_SOCKET_PATH": str(self.tmp / "no-herdr.sock"),
            })
        built.update(extra)
        return built

    def run(self, *args: str, timeout: float = 30.0, **extra: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(SERVICE_LAUNCHER), *args],
            env=self.env(**extra),
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )

    def record(self, name: str) -> dict | None:
        path = self.record_dir / f"{name}.json"
        return json.loads(path.read_text(encoding="utf-8")) if path.is_file() else None

    def handle_of(self, record: dict) -> str:
        key = "block_id" if self.backend == "rex" else "pane_id"
        value = record.get(key)
        assert isinstance(value, str) and value, f"expected {key!r} in record: {record}"
        return value

    def live_handles(self) -> set[str]:
        state = json.loads(self.state_file.read_text(encoding="utf-8"))
        if self.backend == "rex":
            return set(state["blocks"].keys())
        return set(state["panes"].keys())

    def drop_handle(self, handle: str) -> None:
        """Simulate the user closing the service's window/pane by hand in the fake state."""
        state = json.loads(self.state_file.read_text(encoding="utf-8"))
        if self.backend == "rex":
            block = state["blocks"].pop(handle, None)
            if block and block.get("pid"):
                hygiene.kill(block["pid"], group=True)
            if block:
                state["windows"] = [w for w in state["windows"] if w["window_id"] != block["window_id"]]
        else:
            state["panes"].pop(handle, None)
        self.state_file.write_text(json.dumps(state), encoding="utf-8")

    def cleanup(self) -> None:
        if self.backend == "rex" and self.state_file.is_file():
            state = json.loads(self.state_file.read_text(encoding="utf-8"))
            for pid in state.get("pids", []):
                hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), self.tmp)


@pytest.fixture(params=BACKEND_NAMES)
def harness(request: pytest.FixtureRequest) -> Iterator[ServiceHarness]:
    backend: str = request.param
    tmp = hygiene.mkdtemp(f"svc-conf-{backend}-")
    driver = ServiceHarness(backend, tmp)
    try:
        yield driver
    finally:
        driver.cleanup()
        shutil.rmtree(tmp, ignore_errors=True)


def test_service_start_list_restart_stop_lifecycle(harness: ServiceHarness) -> None:
    started = harness.run("start", "web", "--cwd", str(harness.cwd), "--", "sleep", "30")
    assert started.returncode == 0, started.stdout + started.stderr

    rec1 = harness.record("web")
    assert rec1 is not None, "start must write a service record"
    first_handle = harness.handle_of(rec1)
    assert first_handle in harness.live_handles()

    listed1 = harness.run("list")
    assert listed1.returncode == 0, listed1.stderr
    assert "web\trunning" in listed1.stdout
    assert first_handle in listed1.stdout
    assert "stop web" in listed1.stdout

    restarted = harness.run("restart", "web")
    assert restarted.returncode == 0, restarted.stdout + restarted.stderr

    rec2 = harness.record("web")
    assert rec2 is not None
    second_handle = harness.handle_of(rec2)
    assert second_handle != first_handle, "restart must launch a fresh pane/block"
    assert first_handle not in harness.live_handles(), "restart must stop/close the previous pane/block"
    assert second_handle in harness.live_handles()

    listed2 = harness.run("list")
    assert listed2.returncode == 0, listed2.stderr
    assert "web\trunning" in listed2.stdout
    assert second_handle in listed2.stdout

    stopped = harness.run("stop", "web")
    assert stopped.returncode == 0, stopped.stdout + stopped.stderr
    assert second_handle not in harness.live_handles()
    rec_stopped = harness.record("web")
    assert rec_stopped is not None and rec_stopped.get("stopped_at"), "stop must keep launch spec with stopped_at"

    listed3 = harness.run("list")
    assert listed3.returncode == 0, listed3.stderr
    assert "web\tstopped" in listed3.stdout
    assert "restart web" in listed3.stdout

    again = harness.run("stop", "web")
    assert again.returncode == 0, again.stdout + again.stderr
    assert "already stopped" in again.stdout


def test_service_start_validation_and_unknown_restart_refused(harness: ServiceHarness) -> None:
    bad_cwd = harness.run("start", "badcwd", "--cwd", str(harness.tmp / "does-not-exist"), "--", "sleep", "5")
    assert bad_cwd.returncode == 1
    assert "--cwd" in bad_cwd.stderr
    assert harness.record("badcwd") is None
    assert harness.live_handles() == set()

    bad_ready = harness.run("start", "badrx", "--cwd", str(harness.cwd), "--ready", "[", "--", "sleep", "5")
    assert bad_ready.returncode == 1
    assert "--ready" in bad_ready.stderr
    assert harness.record("badrx") is None
    assert harness.live_handles() == set()

    ghost = harness.run("restart", "ghost")
    assert ghost.returncode == 1
    assert "ghost" in ghost.stderr


def test_service_closed_obeys_pane_state_hook_capability(harness: ServiceHarness) -> None:
    started = harness.run("start", "api", "--cwd", str(harness.cwd), "--", "sleep", "30")
    assert started.returncode == 0, started.stdout + started.stderr
    before = harness.record("api")
    assert before is not None
    handle = harness.handle_of(before)

    if has_capability(harness.backend, Capability.PANE_STATE_HOOK):
        # On Herdr: simulate the pane vanishing, then fire the laneguard `closed` hook.
        harness.drop_handle(handle)
        res = harness.run("closed", handle, "--name", "api")
        assert res.returncode == 0, res.stdout + res.stderr
        after = harness.record("api")
        assert after is not None and after.get("gone_at"), "closed hook must record gone_at on Herdr"
        listed = harness.run("list")
        assert listed.returncode == 0, listed.stderr
        assert "closed by hand" in listed.stdout
    else:
        # On Rex: `closed` requires pane-state-hook -> exit 69 naming the gap, and no record mutation.
        res = harness.run("closed", handle, "--name", "api")
        assert res.returncode == EX_UNAVAILABLE == 69, res.stdout + res.stderr
        assert Capability.PANE_STATE_HOOK.flag in res.stderr
        assert "docs/mux.md" in res.stderr
        assert "nothing was changed (not a lane result)" in res.stderr
        assert harness.record("api") == before, "refused `closed` must not modify the service record"
        assert harness.run("stop", "api").returncode == 0


# ---------------------------------------------------------------------------
# Direct ServiceCore lifecycle conformance
# ---------------------------------------------------------------------------

class _StubBackend(service_core.Backend):
    prog = "stub-service"
    state_parts = ("stub-service",)
    doc = "Stub service.\n\nDetailed help."

    def __init__(self, backend_name: str) -> None:
        self.name = backend_name
        self.calls: list[tuple[str, object]] = []

    def start(self, args: argparse.Namespace) -> int:
        self.calls.append(("start", args.name))
        return 0

    def relaunch(self, name: str, data: service_core.Record, workspace: str | None, given: dict | None) -> int:
        self.calls.append(("relaunch", (name, workspace, data.get("command"))))
        return 0

    def stop_one(self, name: str) -> int:
        self.calls.append(("stop_one", name))
        return 0

    def state_of(self, name: str, data: service_core.Record) -> tuple[str, bool]:
        return ("running", True)

    def handle_text(self, data: service_core.Record) -> str:
        return str(data.get("handle", "-"))

    def hidden(self, args: argparse.Namespace) -> int:
        self.calls.append(("hidden", (args.action, args.pane)))
        return 0


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_service_core_dispatches_lifecycle_and_gates_closed(backend: str, tmp_path: Path) -> None:
    stub = _StubBackend(backend)
    core = service_core.ServiceCore(stub)
    with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(tmp_path)}):
        core.store.write_record("svc", {"command": ["sleep", "5"], "handle": "h1"})

        assert core.main(["restart", "svc"]) == 0
        assert ("relaunch", ("svc", None, ["sleep", "5"])) in stub.calls

        assert core.main(["stop", "svc"]) == 0
        assert ("stop_one", "svc") in stub.calls

        out, err = io.StringIO(), io.StringIO()
        if has_capability(backend, Capability.PANE_STATE_HOOK):
            with redirect_stdout(out), redirect_stderr(err):
                rc = core.main(["closed", "h1", "--name", "svc"])
            assert rc == 0
            assert ("hidden", ("closed", "h1")) in stub.calls
        else:
            with redirect_stdout(out), redirect_stderr(err), pytest.raises(SystemExit) as raised:
                core.main(["closed", "h1", "--name", "svc"])
            assert raised.value.code == EX_UNAVAILABLE == 69
            assert Capability.PANE_STATE_HOOK.flag in err.getvalue()
            assert ("hidden", ("closed", "h1")) not in stub.calls
