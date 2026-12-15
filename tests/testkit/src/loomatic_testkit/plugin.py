"""pytest plugin of the hermetic suite (`uv run pytest -n auto`, or scripts/check_all.py around it).

Registered through the testkit's pytest11 entry point (tests/testkit/pyproject.toml), so pytest loads it once in every
run of the workspace's environment, before any conftest and before the xdist workers start: they and every process a
test starts inherit what it sets:
- the gate's hermetic environment (environment.hermetic_env of environment.source_environment): no bytecode written,
  no global Git config, no Rex agent setup or terminal notice, no lane markers, no XDG base directories, no
  multiplexer session or harness home of the caller, LANE_HEAVY_DIR_REQUIRED=1, LANE_HEAVY_CPU_SAMPLE_S=0;
- a temporary HOME for the run (TEST_HOME names it; removed at the end), so nothing reads or writes the caller's
  home; uv keeps the caller's cache and Python installs (UV_CACHE_DIR, UV_PYTHON_INSTALL_DIR), as on the
  --machine suites, with UV_PYTHON_DOWNLOADS=never so install tests never download CPython.
It records the ids of the failed tests in pytest's cache (FAILED_KEY), a unittest subTest's failure included (pytest's
own last-failed record leaves those out): check_all.py retries exactly them.

STARTED_IN_A_TEST tells a conftest whether this run was started by a test of an outer run (pytest sets
PYTEST_CURRENT_TEST only while a test runs, and xdist workers start without it); the hermetic environment drops that
variable, so this is the one place that still knows (tools/mux/tests/conftest.py gives such a run its own fake-rex
run id).
"""
from __future__ import annotations

import os
import shutil
import sys
import tempfile
from collections.abc import Mapping
from pathlib import Path

import pytest

from loomatic_testkit.environment import hermetic_env, source_environment

sys.dont_write_bytecode = True

FAILED_KEY = "check_all/failed"  # read by check_all.failed_tests()
TEST_HOME = "LOOMATIC_TEST_HOME"  # the run's temporary HOME, set once (xdist workers inherit it)
STARTED_IN_A_TEST = "PYTEST_CURRENT_TEST" in os.environ
failed: set[str] = set()
created_home: str | None = None


def isolated_home(env: dict[str, str], caller: Mapping[str, str]) -> str | None:
    """Point HOME at a new temporary directory, uv at the caller's cache and Python installs (with downloads off);
    None (nothing done) when HOME already is the run's (an xdist worker, or a nested run)."""
    if env.get(TEST_HOME) and env.get("HOME") == env[TEST_HOME]:
        return None
    real = Path(caller.get("HOME") or Path.home())
    env.setdefault("UV_CACHE_DIR", str(Path(caller.get("XDG_CACHE_HOME") or real / ".cache") / "uv"))
    env.setdefault("UV_PYTHON_INSTALL_DIR",
                   str(Path(caller.get("XDG_DATA_HOME") or real / ".local/share") / "uv/python"))
    env["UV_PYTHON_DOWNLOADS"] = "never"
    home = tempfile.mkdtemp(prefix="loomatic-test-home-")
    env["HOME"] = env[TEST_HOME] = home
    return home


def hermetic() -> dict[str, str]:
    global created_home
    env = hermetic_env(source_environment(os.environ))
    env.pop("PYTEST_CURRENT_TEST", None)
    created_home = isolated_home(env, os.environ)
    return env


def apply(env: dict[str, str]) -> None:
    for key in set(os.environ) - set(env):
        del os.environ[key]
    os.environ.update(env)


apply(hermetic())


def pytest_runtest_logreport(report: pytest.TestReport) -> None:
    """Every failed test, a subTest's report included (on the controller xdist replays the workers' reports)."""
    if report.failed:
        failed.add(report.nodeid)


def pytest_sessionfinish(session: pytest.Session, exitstatus: int) -> None:
    """On the controller (or a run without xdist): record the failed tests."""
    if hasattr(session.config, "workerinput") or session.config.option.collectonly:
        return
    cache = getattr(session.config, "cache", None)
    if cache is not None:
        cache.set(FAILED_KEY, sorted(failed))


def pytest_unconfigure(config: pytest.Config) -> None:
    """The process that made the temporary HOME removes it."""
    if created_home:
        shutil.rmtree(created_home, ignore_errors=True)
