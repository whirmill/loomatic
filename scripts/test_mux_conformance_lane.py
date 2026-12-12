#!/usr/bin/env python3
"""Parameterised lane lifecycle conformance suite over both Herdr and Rex fakes (issue #1).

Runs the exact same scenarios through mux/bin/lane with mux_shared.seam_env("lane", backend, ...)
against FAKE_HERDR_SERVER (Herdr) and FAKE_REX + FAKE_AGENT (Rex) from scripts/fake_mux_fixtures.py:
- start -> status -> send (--no-wait) -> wait (--foreground) -> close -> status (gone)
- start -> send (--foreground, combined submit + settle wait) -> close
- start -> send (--no-wait) -> result file completion (wait --until-file --foreground) -> close
- refusing duplicate lane start and closing an unknown lane
"""
from __future__ import annotations

import json
import shutil
import subprocess
import sys
import time
from collections.abc import Iterator
from pathlib import Path

import pytest

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parents[1]
MUX_LIB = ROOT / "mux/lib"
SCRIPTS = ROOT / "scripts"
HERDR_BIN = ROOT / "herdr/bin"
LANE_LAUNCHER = ROOT / "mux/bin/lane"
for _entry in (MUX_LIB, SCRIPTS):
    if str(_entry) not in sys.path:
        sys.path.insert(0, str(_entry))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import (  # noqa: E402
    FAKE_AGENT,
    FAKE_HERDR_SERVER,
    FAKE_REX,
    FAKE_SHELL,
    write_fakes,
)
from gate_python import system_path  # noqa: E402
from mux_lane import backend as lane_backend  # noqa: E402
from mux_shared import BACKEND_NAMES, seam_env  # noqa: E402

REX_SESSION = "session:01-conformance"
REX_CALLER = "block:00-caller"
HERDR_CALLER = "w1:p1"


@pytest.fixture(scope="module", autouse=True)
def _install_hygiene() -> None:
    hygiene.install()


class LaneHarness:
    """Unified test driver over either backend's fake via mux/bin/lane and seam_env."""

    def __init__(self, backend: str, tmp: Path) -> None:
        self.backend = backend
        self.tmp = tmp
        self.bin_dir = tmp / "bin"
        self.state_home = tmp / "state"
        self.lanes_dir = self.state_home / "herdr-lane"
        self.home = tmp / "home"
        self.home.mkdir()
        self.cwd = tmp / "worktree"
        self.cwd.mkdir()

        # Hermetic low-load heavy report so workstation load never refuses lane start.
        self.heavy = tmp / "heavy-status.py"
        self.heavy.write_text(
            "import json\n"
            "print(json.dumps({'load': [0.1], 'cores': 8, 'lane_budget': 6, 'slots': [], 'max': 2}))\n",
            encoding="utf-8",
        )

        self.state_file = tmp / f"{backend}-state.json"
        self.log_file = tmp / f"{backend}-calls.log"
        self.log_file.touch()

        if backend == "rex":
            write_fakes(
                self.bin_dir,
                {"rex": FAKE_REX, "claude": FAKE_AGENT, "codex": FAKE_AGENT, "pi": FAKE_AGENT,
                 "agy": FAKE_AGENT, "ksh": FAKE_SHELL},
            )
            self.state_file.write_text(json.dumps({
                "session": REX_SESSION,
                "serial": 0,
                "windows": [],
                "pids": [],
                "dir": str(tmp),
                "log": str(self.log_file),
                "blocks": {
                    REX_CALLER: {"window_id": "window:00", "session": REX_SESSION, "label": "coordinator"},
                },
            }), encoding="utf-8")
        else:
            write_fakes(
                self.bin_dir,
                {"herdr": FAKE_HERDR_SERVER, "claude": FAKE_AGENT, "codex": FAKE_AGENT,
                 "pi": FAKE_AGENT, "agy": FAKE_AGENT},
            )
            self.state_file.write_text(json.dumps({
                "panes": [
                    {"pane_id": HERDR_CALLER, "tab_id": "w1:t1", "workspace_id": "w1", "label": "coordinator"},
                ],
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
            "CLAUDE_CODE_SESSION_ID": "coordinator-session",
            "HERDR_HEAVY_BIN": str(self.heavy),
            "LANE_AUTO_PRUNE": "0",
            **hygiene.env(),
        }
        built = seam_env("lane", self.backend, self.bin_dir, base, commands_dir=HERDR_BIN)
        if self.backend == "rex":
            built.update({
                "REX_BLOCK": REX_CALLER,
                "FAKE_REX_STATE": str(self.state_file),
                "SHELL": str(self.bin_dir / "ksh"),
                "HERDR_LANE_REX_QUIET_READY_S": "0.3",
                "HERDR_LANE_REX_PASTE_SETTLE_S": "0.05",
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
            [sys.executable, str(LANE_LAUNCHER), *args],
            env=self.env(**extra),
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )

    def live_pane_ids(self) -> set[str]:
        state = json.loads(self.state_file.read_text(encoding="utf-8"))
        if self.backend == "rex":
            return set(state["blocks"].keys())
        return {pane["pane_id"] for pane in state["panes"]}

    def record(self, name: str) -> dict | None:
        path = self.lanes_dir / f"{name}.lane"
        return json.loads(path.read_text(encoding="utf-8")) if path.is_file() else None

    def cleanup(self) -> None:
        if self.backend == "rex" and self.state_file.is_file():
            state = json.loads(self.state_file.read_text(encoding="utf-8"))
            pids = list(state.get("pids", []))
            harnesses = self.tmp / "harness.pids"
            if harnesses.is_file():
                pids += [int(line) for line in harnesses.read_text(encoding="utf-8").split() if line.isdigit()]
            for pid in pids:
                hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), self.tmp)


@pytest.fixture(params=BACKEND_NAMES)
def harness(request: pytest.FixtureRequest) -> Iterator[LaneHarness]:
    backend: str = request.param
    tmp = hygiene.mkdtemp(f"lane-conf-{backend}-")
    driver = LaneHarness(backend, tmp)
    try:
        yield driver
    finally:
        driver.cleanup()
        shutil.rmtree(tmp, ignore_errors=True)


def test_lane_start_send_wait_close_lifecycle(harness: LaneHarness) -> None:
    started = harness.run("start", "alpha", "--kind", "claude", "--cwd", str(harness.cwd))
    assert started.returncode == 0, started.stdout + started.stderr

    rec = harness.record("alpha")
    assert rec is not None, "start must write a lane record"
    assert lane_backend.record_backend(rec) == harness.backend
    pane_id = rec["pane_id"]
    assert pane_id in harness.live_pane_ids()

    status = harness.run("status", "--json")
    assert status.returncode == 0, status.stderr
    rows = json.loads(status.stdout)
    assert [row["lane"] for row in rows] == ["alpha"]
    assert rows[0]["pane_id"] == pane_id
    assert rows[0]["kind"] == "claude"

    sent = harness.run("send", "alpha", "hello from conformance", "--no-wait")
    assert sent.returncode == 0, sent.stdout + sent.stderr

    waited = harness.run("wait", "alpha", "--foreground")
    assert waited.returncode == 0, waited.stdout + waited.stderr
    assert "alpha" in waited.stdout

    closed = harness.run("close", "alpha")
    assert closed.returncode == 0, closed.stdout + closed.stderr
    assert harness.record("alpha") is None
    assert pane_id not in harness.live_pane_ids()

    after = harness.run("status", "--json")
    assert after.returncode == 0, after.stderr
    assert json.loads(after.stdout) == []


def test_lane_send_foreground_waits_for_settle(harness: LaneHarness) -> None:
    started = harness.run("start", "beta", "--kind", "claude", "--cwd", str(harness.cwd))
    assert started.returncode == 0, started.stdout + started.stderr

    sent = harness.run("send", "beta", "quick prompt", "--foreground")
    assert sent.returncode == 0, sent.stdout + sent.stderr
    assert "beta" in sent.stdout

    closed = harness.run("close", "beta")
    assert closed.returncode == 0, closed.stdout + closed.stderr


def test_lane_wait_until_file_completes_on_result_done(harness: LaneHarness) -> None:
    started = harness.run("start", "gamma", "--kind", "claude", "--cwd", str(harness.cwd))
    assert started.returncode == 0, started.stdout + started.stderr

    result_file = harness.tmp / "gamma-result.md"
    sent = harness.run("send", "gamma", "do work", "--no-wait")
    assert sent.returncode == 0, sent.stdout + sent.stderr

    # Write a fresh result file strictly after send recorded its timestamp.
    time.sleep(0.05)
    result_file.write_text("completed cleanly\nRESULT: done\n", encoding="utf-8")

    waited = harness.run("wait", "gamma", "--until-file", str(result_file), "--foreground")
    assert waited.returncode == 0, waited.stdout + waited.stderr
    assert "RESULT: done" in waited.stdout
    assert str(result_file) in waited.stdout

    shown = harness.run("result", "gamma", "--file", str(result_file))
    assert shown.returncode == 0, shown.stdout + shown.stderr
    assert "completed cleanly" in shown.stdout
    assert "RESULT: done" in shown.stdout

    closed = harness.run("close", "gamma")
    assert closed.returncode == 0, closed.stdout + closed.stderr


def test_lane_duplicate_start_and_unknown_close_are_refused(harness: LaneHarness) -> None:
    first = harness.run("start", "dup", "--kind", "claude", "--cwd", str(harness.cwd))
    assert first.returncode == 0, first.stdout + first.stderr

    second = harness.run("start", "dup", "--kind", "claude", "--cwd", str(harness.cwd))
    assert second.returncode != 0, "starting a lane whose record is still active must fail"

    missing = harness.run("close", "no-such-lane")
    assert missing.returncode != 0, "closing an unknown lane must fail"

    closed = harness.run("close", "dup")
    assert closed.returncode == 0, closed.stdout + closed.stderr
