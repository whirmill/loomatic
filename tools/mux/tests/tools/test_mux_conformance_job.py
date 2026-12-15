#!/usr/bin/env python3
"""Parameterised mux-job conformance suite over both Herdr and Rex fakes (issue #1).

Runs the exact same scenarios through mux/bin/mux-job with mux_shared.seam_env("mux-job", backend, ...)
against both backends' fakes:
- run -> wait --foreground -> status --json -> log -> clean (happy path, RESULT: done)
- failed job reports RESULT: BLOCKED exit N and status == failed
- run -> stop -> status == stopped -> clean (kills process group and closes window/tab)
- duplicate running job name is refused without overwriting the live job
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
JOB_LAUNCHER = ROOT / "mux/bin/mux-job"
for _entry in (MUX_LIB, SCRIPTS):
    if str(_entry) not in sys.path:
        sys.path.insert(0, str(_entry))

import fake_rex_hygiene as hygiene  # noqa: E402
from fake_mux_fixtures import FAKE_SHELL, write_fakes  # noqa: E402
from gate_python import system_path  # noqa: E402
from mux_shared import BACKEND_NAMES, seam, seam_env  # noqa: E402
from test_mux_herdr_job import FAKE_HERDR as FAKE_HERDR_JOB  # noqa: E402
from test_mux_rex_job import FAKE_REX as FAKE_REX_JOB  # noqa: E402

REX_SESSION = "session:01-job-conf"
REX_CALLER = "block:00-caller"
HERDR_WORKSPACE = "w1"
HERDR_CALLER = "w1:p1"


@pytest.fixture(scope="module", autouse=True)
def _install_hygiene() -> None:
    hygiene.install()


class JobHarness:
    """Unified mux-job test driver over either backend's fake via mux/bin/mux-job and seam_env."""

    def __init__(self, backend: str, tmp: Path) -> None:
        self.backend = backend
        self.tmp = tmp
        self.bin_dir = tmp / "bin"
        self.state_home = tmp / "state"
        self.home = tmp / "home"
        self.home.mkdir()
        self.cwd = tmp / "project"
        self.cwd.mkdir()
        self.record_dir = self.state_home.joinpath(*seam("mux-job", backend).records)

        self.state_file = tmp / f"{backend}-job-state.json"
        self.log_file = tmp / f"{backend}-job-calls.jsonl"
        self.log_file.touch()

        if backend == "rex":
            write_fakes(self.bin_dir, {"rex": FAKE_REX_JOB, "fake-shell": FAKE_SHELL})
            self.state_file.write_text(json.dumps({
                "session": REX_SESSION,
                "serial": 0,
                "windows": [],
                "blocks": {},
                "pids": [],
                "dir": str(tmp),
                "log": str(self.log_file),
            }), encoding="utf-8")
        else:
            write_fakes(self.bin_dir, {"herdr": FAKE_HERDR_JOB, "fake-shell": FAKE_SHELL})
            self.state_file.write_text(json.dumps({
                "workspace": HERDR_WORKSPACE,
                "serial": 0,
                "panes": {},
                "pids": [],
                "dir": str(tmp),
                "log": str(self.log_file),
            }), encoding="utf-8")

    def env(self, **extra: str) -> dict[str, str]:
        base = {
            "PATH": system_path(),
            "HOME": str(self.home),
            "XDG_STATE_HOME": str(self.state_home),
            "SHELL": str(self.bin_dir / "fake-shell"),
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
            "MUX_NOTICE_TTY": "none",
            "MUX_JOB_CLOSE_DELAY_S": "0.05",
            "MUX_JOB_STOP_S": "0.3",
            "MUX_JOB_KILL_S": "0.3",
            "MUX_JOB_STOP_RECORD_S": "0.5",
            "MUX_JOB_POLL_S": "0.05",
            "MUX_JOB_AUTO_PRUNE": "0",
            **hygiene.env(),
        }
        built = seam_env("mux-job", self.backend, self.bin_dir, base, commands_dir=HERDR_BIN)
        if self.backend == "rex":
            built.update({
                "REX_BLOCK": REX_CALLER,
                "FAKE_REX_STATE": str(self.state_file),
                "FAKE_REX_REQUIRE_AUTOSTART": "1",
            })
        else:
            built.update({
                "HERDR_PANE_ID": HERDR_CALLER,
                "HERDR_ENV": "1",
                "FAKE_HERDR_STATE": str(self.state_file),
                "FAKE_HERDR_CALLER": HERDR_CALLER,
                "HERDR_SOCKET_PATH": str(self.tmp / "no-herdr.sock"),
            })
        built.update(extra)
        return built

    def run(self, *args: str, timeout: float = 30.0, **extra: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(
            [sys.executable, str(JOB_LAUNCHER), *args],
            env=self.env(**extra),
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )

    def status_rows(self, *names: str) -> list[dict]:
        done = self.run("status", *names, "--json")
        assert done.returncode == 0, done.stdout + done.stderr
        return list(json.loads(done.stdout)["jobs"])

    def wait_until(self, predicate, timeout: float = 10.0) -> bool:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return True
            time.sleep(0.02)
        return bool(predicate())

    def cleanup(self) -> None:
        if self.state_file.is_file():
            state = json.loads(self.state_file.read_text(encoding="utf-8"))
            for pid in state.get("pids", []):
                hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), self.tmp)


@pytest.fixture(params=BACKEND_NAMES)
def harness(request: pytest.FixtureRequest) -> Iterator[JobHarness]:
    backend: str = request.param
    tmp = hygiene.mkdtemp(f"job-conf-{backend}-")
    driver = JobHarness(backend, tmp)
    try:
        yield driver
    finally:
        driver.cleanup()
        shutil.rmtree(tmp, ignore_errors=True)


def test_job_run_wait_status_log_clean_lifecycle(harness: JobHarness) -> None:
    started = harness.run("run", "build", "--cwd", str(harness.cwd), "--", "sh", "-c", "echo hello-conformance")
    assert started.returncode == 0, started.stdout + started.stderr
    assert str(harness.record_dir / "build.log") in started.stdout
    assert str(harness.record_dir / "build.result") in started.stdout

    waited = harness.run("wait", "build", "--foreground")
    assert waited.returncode == 0, waited.stdout + waited.stderr
    assert "hello-conformance" in waited.stdout
    assert "RESULT: done" in waited.stdout

    rows = harness.status_rows("build")
    assert len(rows) == 1
    assert rows[0]["name"] == "build"
    assert rows[0]["state"] == "done"
    assert rows[0]["exit_code"] == 0

    logged = harness.run("log", "build", "--lines", "20")
    assert logged.returncode == 0, logged.stderr
    assert "hello-conformance" in logged.stdout

    cleaned = harness.run("clean", "build")
    assert cleaned.returncode == 0, cleaned.stdout + cleaned.stderr
    assert harness.status_rows() == []
    assert not (harness.record_dir / "build.json").exists()
    assert not (harness.record_dir / "build.log").exists()
    assert not (harness.record_dir / "build.result").exists()


def test_job_failure_reports_blocked_exit_code(harness: JobHarness) -> None:
    started = harness.run("run", "failjob", "--cwd", str(harness.cwd), "--", "sh", "-c", "echo kaboom; exit 7")
    assert started.returncode == 0, started.stdout + started.stderr

    waited = harness.run("wait", "failjob", "--foreground")
    assert waited.returncode == 0, waited.stdout + waited.stderr
    assert "kaboom" in waited.stdout
    assert "RESULT: BLOCKED exit 7" in waited.stdout

    rows = harness.status_rows("failjob")
    assert len(rows) == 1
    assert rows[0]["state"] == "failed"
    assert rows[0]["exit_code"] == 7

    cleaned = harness.run("clean", "failjob")
    assert cleaned.returncode == 0, cleaned.stderr
    assert harness.status_rows() == []


def test_job_stop_terminates_running_job_and_clean_removes_it(harness: JobHarness) -> None:
    marker = harness.tmp / "running.flag"
    started = harness.run(
        "run", "sleeper", "--cwd", str(harness.cwd), "--",
        "sh", "-c", f"echo started > '{marker}'; sleep 30",
    )
    assert started.returncode == 0, started.stdout + started.stderr
    assert harness.wait_until(marker.exists, timeout=5.0), "job command never started"

    rows = harness.status_rows("sleeper")
    assert len(rows) == 1 and rows[0]["state"] == "running", rows

    stopped = harness.run("stop", "sleeper")
    assert stopped.returncode == 0, stopped.stdout + stopped.stderr

    rows = harness.status_rows("sleeper")
    assert len(rows) == 1 and rows[0]["state"] == "stopped", rows
    result_text = (harness.record_dir / "sleeper.result").read_text(encoding="utf-8")
    assert "RESULT: BLOCKED" in result_text

    cleaned = harness.run("clean", "sleeper")
    assert cleaned.returncode == 0, cleaned.stderr
    assert harness.status_rows() == []


def test_job_duplicate_running_name_is_refused(harness: JobHarness) -> None:
    marker = harness.tmp / "dup.flag"
    first = harness.run(
        "run", "dupjob", "--cwd", str(harness.cwd), "--",
        "sh", "-c", f"echo up > '{marker}'; sleep 30",
    )
    assert first.returncode == 0, first.stdout + first.stderr
    assert harness.wait_until(marker.exists, timeout=5.0), "first job never started"

    second = harness.run("run", "dupjob", "--cwd", str(harness.cwd), "--", "true")
    assert second.returncode != 0, "reusing the name of a running job must be refused"

    stopped = harness.run("stop", "dupjob")
    assert stopped.returncode == 0, stopped.stderr
    assert harness.run("clean", "dupjob").returncode == 0
