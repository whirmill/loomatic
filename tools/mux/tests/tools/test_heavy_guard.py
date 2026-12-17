"""The mux suites' guard on the machine's real lane-heavy slot directory (tests/heavy_guard.py, #234): it records
in-process accesses to the guarded directory, the suite runs it for /tmp/lane-heavy-<uid>, and a test that touches
that directory fails. Nothing here touches the real directory: sys.audit raises the events without any access."""
from __future__ import annotations

import os
import subprocess
import sys
from pathlib import Path

import pytest

import heavy_guard

TESTS = Path(__file__).resolve().parents[1]


def test_the_guard_records_every_access_inside_its_directory_and_nothing_else(tmp_path: Path) -> None:
    guarded, other = tmp_path / "lane-heavy-guarded", tmp_path / "other"
    guarded.mkdir()
    other.mkdir()
    guard = heavy_guard.Guard([guarded]).install()
    try:
        (guarded / "slot-1.json").write_text("{}")
        (guarded / "waiting").mkdir()
        list(guarded.glob("slot-*.json"))
        os.listdir(guarded / "waiting")
        os.close(os.open(guarded / "slot-1.lock", os.O_CREAT | os.O_RDWR, 0o600))
        (guarded / "slot-1.json").unlink()
        (other / "slot-1.json").write_text("{}")  # outside: not recorded
        list(other.glob("*"))
        (tmp_path / "lane-heavy-guarded-not").mkdir()  # a sibling sharing the prefix is outside too
        touched = list(guard.touched)
        failure = guard.failure()
        guard.reset()
        guard.armed = False
        (guarded / "after").write_text("")  # disarmed: not recorded
    finally:
        guard.armed = False
    root = os.path.realpath(guarded)
    assert {entry.split(" ", 1)[0] for entry in touched} == {"open", "os.mkdir", "os.scandir", "os.listdir",
                                                               "os.remove"}, touched
    assert all(entry.split(" ", 1)[1].startswith(root) for entry in touched), touched
    assert failure is not None and f"open {root}/slot-1.json" in failure and "LANE_HEAVY_DIR" in failure
    assert guard.touched == [] and guard.failure() is None


def test_the_suite_guards_the_machines_default_directory(pytestconfig: pytest.Config) -> None:
    real = heavy_guard.real_default()
    assert real == Path("/tmp") / f"lane-heavy-{os.getuid()}"
    assert heavy_guard.GUARD.armed
    hook = pytestconfig.pluginmanager.hook
    for name, function in (("pytest_runtest_setup", heavy_guard.pytest_runtest_setup),
                           ("pytest_runtest_call", heavy_guard.pytest_runtest_call)):
        assert function in [impl.function for impl in getattr(hook, name).get_hookimpls()], name  # conftest.py's
    sys.audit("open", str(real / "slot-1.json"), "r", 0)  # the event alone: no file is opened
    try:
        assert f"open {real / 'slot-1.json'}" in (heavy_guard.GUARD.failure() or "")  # the path as audited (/tmp, not macOS's /private/tmp)
    finally:
        heavy_guard.GUARD.reset()  # this test touched nothing


def test_a_test_that_touches_the_default_directory_fails(tmp_path: Path) -> None:
    # A pytest run with the guard's hooks (-p heavy_guard, as conftest.py imports them): the test raising an access
    # event for /tmp/lane-heavy-<uid> fails and names it; the one using its own directory passes.
    (tmp_path / "test_touch.py").write_text(
        "import os, sys\n"
        "def test_touches_the_default():\n"
        f"    sys.audit('os.scandir', '/tmp/lane-heavy-{os.getuid()}')\n"
        "def test_uses_its_own(tmp_path):\n"
        "    list(tmp_path.glob('*'))\n")
    env = {**os.environ, "PYTHONPATH": os.pathsep.join(filter(None, [str(TESTS), os.environ.get("PYTHONPATH")]))}
    done = subprocess.run([sys.executable, "-m", "pytest", "-q", "-p", "heavy_guard", "-p", "no:cacheprovider",
                           "--rootdir", str(tmp_path), "test_touch.py"], cwd=tmp_path, env=env, capture_output=True,
                          text=True, timeout=120)
    assert done.returncode == 1, done.stdout + done.stderr
    assert "1 failed, 1 passed" in done.stdout, done.stdout
    assert "FAILED test_touch.py::test_touches_the_default" in done.stdout, done.stdout
    assert "the test touched the machine's real lane-heavy slot directory" in done.stdout, done.stdout
