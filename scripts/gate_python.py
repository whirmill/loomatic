"""The gate's own interpreter for whatever a test starts through a hermetic PATH.

A test that runs code with PATH=<its fakes>:/usr/bin:/bin lets `python3` resolve to /usr/bin/python3: every
`#!/usr/bin/env python3` fake, launcher or hook it starts then runs there. On macOS that is the Command Line Tools'
Python 3.9, which can crash at start on a busy gate machine (SIGSEGV within milliseconds of its launch) and then
shows a "Python quit unexpectedly" dialog. system_path() builds that PATH with a directory holding only `python3`
and `python`, links to the gate's interpreter (sys.executable), ahead of the system directories: what a test starts
runs on the gate's Python, never on the system's.

check_gate_python.py fails the gate when a test spells a system directory itself instead of calling system_path().
"""
from __future__ import annotations

import atexit
import os
import shutil
import sys
import tempfile
from pathlib import Path

SYSTEM_DIRS = ("/usr/bin", "/bin")
SBIN_DIRS = ("/usr/sbin", "/sbin")
NAMES = ("python3", "python")

_python_dir: Path | None = None


def python_dir() -> Path:
    """A directory of this process holding `python3` and `python`, links to sys.executable (removed at exit)."""
    global _python_dir
    if _python_dir is None:
        made = Path(tempfile.mkdtemp(prefix="gate-python-"))
        for name in NAMES:
            (made / name).symlink_to(sys.executable)
        atexit.register(shutil.rmtree, made, True)
        _python_dir = made
    return _python_dir


def system_path(*front: str | os.PathLike[str], sbin: bool = False) -> str:
    """PATH: the given directories, then the gate's python3, then /usr/bin and /bin (and the sbin ones)."""
    return os.pathsep.join([*(os.fspath(entry) for entry in front), str(python_dir()), *SYSTEM_DIRS,
                            *(SBIN_DIRS if sbin else ())])
