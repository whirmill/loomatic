"""The mux suites' guard on the machine's real lane-heavy slot directory (#234): no test may read or write
/tmp/lane-heavy-<uid> (mux_heavy's default, whatever TMPDIR says, so on macOS too; the live lanes' slots), whichever
module or LANE_HEAVY_DIR got it there.

An audit hook (sys.addaudithook: open, os.scandir, os.listdir, os.mkdir and the other file events below), installed
when this module loads, records every in-process access to it; the two hooks at the end fail the test whose setup or
body made one. tools/mux/tests/conftest.py imports them (the controller, each xdist worker, a nested run); `-p
heavy_guard` loads them elsewhere. lstat/stat raise no audit event: they read no slot. A process a test starts is
outside the hook: it gets the run's LANE_HEAVY_DIR from the test kit's plugin, and a test that builds an environment
of its own sets one (test_lane_heavy's static check) or points the default's parent at its own directory (the
mux_heavy.DEFAULT_ROOT constant).
"""
from __future__ import annotations

import os
import sys
from collections.abc import Iterable
from pathlib import Path

import pytest

# Audit events whose first argument is a path (sys.audit's table): every way mux_heavy reaches its directory (open,
# os.open, glob/iterdir, mkdir, unlink, replace).
EVENTS = frozenset({"open", "os.scandir", "os.listdir", "os.mkdir", "os.remove", "os.rmdir", "os.rename",
                    "os.chmod", "os.chown", "os.utime", "os.link", "os.symlink", "os.truncate"})


def real_default() -> Path:
    """The default slot directory lane-heavy uses on this machine (mux_heavy.state_dir without LANE_HEAVY_DIR)."""
    return Path("/tmp") / f"lane-heavy-{os.getuid()}"


class Guard:
    """Records in-process accesses to `directories` while armed; `failure()` names them."""

    def __init__(self, directories: Iterable[Path]) -> None:
        self.roots = sorted({os.path.normpath(str(path)) for directory in directories
                             for path in (directory, os.path.realpath(directory))})
        self.touched: list[str] = []
        self.armed = False

    def hook(self, event: str, args: tuple) -> None:
        if not self.armed or event not in EVENTS or not args:
            return
        raw = args[0]
        if isinstance(raw, int) or raw is None:  # a file descriptor: the path was checked when it was opened
            return
        try:
            path = os.path.normpath(os.path.abspath(os.fsdecode(raw)))
        except (TypeError, ValueError, OSError):
            return
        if any(path == root or path.startswith(root + os.sep) for root in self.roots):
            self.touched.append(f"{event} {path}")

    def install(self) -> Guard:
        sys.addaudithook(self.hook)  # for the life of the process: disarm() turns it off
        self.armed = True
        return self

    def reset(self) -> None:
        self.touched.clear()

    def failure(self) -> str | None:
        """What the current test touched, or None."""
        if not self.touched:
            return None
        seen = list(dict.fromkeys(self.touched))
        listed = "\n  ".join(seen[:10]) + ("\n  ..." if len(seen) > 10 else "")
        return (f"the test touched the machine's real lane-heavy slot directory ({', '.join(self.roots)}); point "
                f"LANE_HEAVY_DIR at a directory of the test's own (the run's is the test kit's):\n  {listed}")


GUARD = Guard([real_default()]).install()


@pytest.hookimpl(wrapper=True)
def pytest_runtest_setup(item: pytest.Item):
    GUARD.reset()  # the guard counts from each test's setup
    return (yield)


@pytest.hookimpl(wrapper=True)
def pytest_runtest_call(item: pytest.Item):
    result = yield
    failure = GUARD.failure()
    if failure:
        pytest.fail(failure, pytrace=False)
    return result
