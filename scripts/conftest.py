"""pytest setup of the hermetic suite (`uv run pytest -n auto`, or scripts/check_all.py around it).

Loaded before the xdist workers start, so they and every process a test starts inherit what it sets:
- the gate's hermetic environment (check_all.hermetic_env of check_all.source_environment): no bytecode written,
  no global Git config, no Rex agent setup or terminal notice, no lane markers, no XDG base directories,
  HERDR_HEAVY_DIR_REQUIRED=1;
- one FAKE_REX_RUN id for the whole run, whose leftover fake-rex processes check_fake_rex_orphans.py looks for
  when the session ends (a leftover fails the run).
It records the ids of the failed tests in pytest's cache (FAILED_KEY), a unittest subTest's failure included (pytest's
own last-failed record leaves those out): check_all.py retries exactly them.
"""
from __future__ import annotations

import os
import secrets
import subprocess
import sys
from pathlib import Path

sys.dont_write_bytecode = True

import pytest  # noqa: E402

import check_all  # noqa: E402

ROOT = Path(__file__).resolve().parents[1]

FAILED_KEY = "check_all/failed"  # read by check_all.failed_tests()
failed: set[str] = set()


def hermetic() -> dict[str, str]:
    env = check_all.hermetic_env(check_all.source_environment(os.environ))
    env.setdefault("FAKE_REX_RUN", f"{os.getpid()}{secrets.token_hex(3)}")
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
