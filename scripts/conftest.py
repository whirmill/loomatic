"""pytest setup of the hermetic suite (`uv run pytest -n auto`, or scripts/check_all.py around it).

Loaded before the xdist workers start, so they and every process a test starts inherit what it sets:
- the gate's hermetic environment (check_all.hermetic_env of check_all.source_environment): no bytecode written,
  no global Git config, no Rex agent setup or terminal notice, no lane markers, no XDG base directories, no
  multiplexer session or harness home of the caller, LANE_HEAVY_DIR_REQUIRED=1, LANE_HEAVY_CPU_SAMPLE_S=0;
- a temporary HOME for the run (TEST_HOME names it; removed at the end), so nothing reads or writes the caller's
  home; uv keeps the caller's cache and Python installs (UV_CACHE_DIR, UV_PYTHON_INSTALL_DIR), as on the
  --machine suites, with UV_PYTHON_DOWNLOADS=never so install tests never download CPython;
- one FAKE_REX_RUN id for the whole run, whose leftover fake-rex processes check_fake_rex_orphans.py looks for
  when the session ends (a leftover fails the run); a pytest run started inside a test gets its own;
It records the ids of the failed tests in pytest's cache (FAILED_KEY), a unittest subTest's failure included (pytest's
own last-failed record leaves those out): check_all.py retries exactly them.
"""
from __future__ import annotations

import os
import secrets
import shutil
import subprocess
import sys
import tempfile
from collections.abc import Mapping
from pathlib import Path

sys.dont_write_bytecode = True

import pytest  # noqa: E402

import check_all  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]

FAILED_KEY = "check_all/failed"  # read by check_all.failed_tests()
TEST_HOME = "LOOMATIC_TEST_HOME"  # the run's temporary HOME, set once (xdist workers inherit it)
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
    env = check_all.hermetic_env(check_all.source_environment(os.environ))
    if env.pop("PYTEST_CURRENT_TEST", None):
        # A pytest run that a test of this suite started (pytest sets this only while a test runs, and xdist
        # workers start without it): its own run id, so its orphan check counts its own fake-rex processes, never
        # those the outer run's other tests still have running.
        env["FAKE_REX_RUN"] = f"{os.getpid()}{secrets.token_hex(3)}"
    env.setdefault("FAKE_REX_RUN", f"{os.getpid()}{secrets.token_hex(3)}")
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
    """On the controller (or a run without xdist): record the failed tests; no fake-rex process of this run may be
    left."""
    if hasattr(session.config, "workerinput") or session.config.option.collectonly:
        return
    cache = getattr(session.config, "cache", None)
    if cache is not None:
        cache.set(FAILED_KEY, sorted(failed))
    result = subprocess.run([sys.executable, str(ROOT / "scripts/check_fake_rex_orphans.py")], cwd=ROOT,
                            capture_output=True, text=True, check=False)
    if result.returncode:
        reporter = session.config.pluginmanager.get_plugin("terminalreporter")
        text = f"check_fake_rex_orphans.py failed (exit {result.returncode}):\n{result.stdout}{result.stderr}"
        if reporter is not None:
            reporter.write_line(text, red=True)
        else:
            print(text, file=sys.stderr)
        session.exitstatus = pytest.ExitCode.TESTS_FAILED


def pytest_unconfigure(config: pytest.Config) -> None:
    """The process that made the temporary HOME removes it."""
    if created_home:
        shutil.rmtree(created_home, ignore_errors=True)
