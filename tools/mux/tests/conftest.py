"""What the mux suites need beyond the testkit's pytest plugin (loomatic_testkit.plugin, loaded by its entry point:
the hermetic environment, the temporary HOME, the record of failed tests).

One FAKE_REX_RUN id for the whole run, whose leftover fake-rex processes fakes/check_fake_rex_orphans.py looks for when
the session ends (a leftover fails the run); a pytest run started inside a test gets its own. Loaded before the xdist
workers start (tools/mux/tests is a testpath of the root and of this member), so they and every process a test starts
inherit the id.

The guard on the machine's real lane-heavy slot directory (heavy_guard.py, #234): a test whose setup or body reads or
writes /tmp/lane-heavy-<uid> in process fails.
"""
from __future__ import annotations

import os
import secrets
import subprocess
import sys
from pathlib import Path

import pytest

from heavy_guard import pytest_runtest_call, pytest_runtest_setup  # noqa: F401 (the guard's hooks)
from loomatic_testkit import plugin

ROOT = Path(__file__).resolve().parents[3]

if plugin.STARTED_IN_A_TEST:
    # A pytest run that a test of this suite started: its own run id, so its orphan check counts its own fake-rex
    # processes, never those the outer run's other tests still have running.
    os.environ["FAKE_REX_RUN"] = f"{os.getpid()}{secrets.token_hex(3)}"
os.environ.setdefault("FAKE_REX_RUN", f"{os.getpid()}{secrets.token_hex(3)}")

# The shell PID a fake Herdr's `pane process-info` names (FAKE_SHELL_PID, the pane's identity: a send keeps its
# assignment record keyed to it, and one the provider cannot tell is refused, #234 B5): one live process with no
# children for the whole run, so no lane engine finds a background job below it. It reads its stdin until the run that
# started it ends (the pipe closes with it, whatever way it ends). A test that sets FAKE_SHELL_PID itself (a fake ps
# listing's shell; "" for a Herdr that names none) keeps its own.
if not os.environ.get("FAKE_SHELL_PID"):
    SHELL_STAND_IN = subprocess.Popen([sys.executable, "-c", "import sys; sys.stdin.buffer.read()"],
                                      stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    os.environ["FAKE_SHELL_PID"] = str(SHELL_STAND_IN.pid)


def pytest_sessionfinish(session: pytest.Session, exitstatus: int) -> None:
    """On the controller (or a run without xdist): no fake-rex process of this run may be left."""
    if hasattr(session.config, "workerinput") or session.config.option.collectonly:
        return
    result = subprocess.run([sys.executable, str(ROOT / "tools/mux/tests/fakes/check_fake_rex_orphans.py")], cwd=ROOT,
                            capture_output=True, text=True, check=False)
    if result.returncode:
        reporter = session.config.pluginmanager.get_plugin("terminalreporter")
        text = f"check_fake_rex_orphans.py failed (exit {result.returncode}):\n{result.stdout}{result.stderr}"
        if reporter is not None:
            reporter.write_line(text, red=True)
        else:
            print(text, file=sys.stderr)
        session.exitstatus = pytest.ExitCode.TESTS_FAILED
