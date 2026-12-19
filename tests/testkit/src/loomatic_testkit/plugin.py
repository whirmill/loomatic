"""pytest plugin of the hermetic suite (`uv run pytest -n auto`: the CI workflows, a lane, a workstation).

Registered through the testkit's pytest11 entry point (tests/testkit/pyproject.toml), so pytest loads it once in every
run of the workspace's environment, before any conftest and before the xdist workers start: they and every process a
test starts inherit what it sets:
- the gate's hermetic environment (environment.hermetic_env of environment.source_environment): no bytecode written,
  no global Git config, no Rex agent setup or terminal notice, no lane markers, no XDG base directories, no
  multiplexer session or harness home of the caller, no caller LANE_HEAVY_* variable;
- a temporary HOME for the run (TEST_HOME names it; removed at the end), so nothing reads or writes the caller's
  home; uv keeps the caller's cache and Python installs (UV_CACHE_DIR, UV_PYTHON_INSTALL_DIR), as on the
  --machine suites, with UV_PYTHON_DOWNLOADS=never so install tests never download CPython;
- LANE_HEAVY_DIR inside that HOME (heavy_dir), so a lane-heavy a test runs never touches the machine's real slots.

STARTED_IN_A_TEST tells a conftest whether this run was started by a test of an outer run (pytest sets
PYTEST_CURRENT_TEST only while a test runs, and xdist workers start without it); the hermetic environment drops that
variable, so this is the one place that still knows (mux's Python conftest gave such a run its own fake-rex run id
until the loomux switchover, #310).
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

TEST_HOME = "LOOMATIC_TEST_HOME"  # the run's temporary HOME, set once (xdist workers inherit it)
STARTED_IN_A_TEST = "PYTEST_CURRENT_TEST" in os.environ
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


def heavy_dir(home: str) -> str:
    """The run's lane-heavy slot directory: inside its temporary HOME, shared by its xdist workers."""
    return str(Path(home) / "lane-heavy")


def hermetic() -> dict[str, str]:
    global created_home
    env = hermetic_env(source_environment(os.environ))
    env.pop("PYTEST_CURRENT_TEST", None)
    created_home = isolated_home(env, os.environ)
    env["LANE_HEAVY_DIR"] = heavy_dir(env[TEST_HOME])
    return env


def apply(env: dict[str, str]) -> None:
    for key in set(os.environ) - set(env):
        del os.environ[key]
    os.environ.update(env)


apply(hermetic())


def pytest_unconfigure(config: pytest.Config) -> None:
    """The process that made the temporary HOME removes it."""
    if created_home:
        shutil.rmtree(created_home, ignore_errors=True)
