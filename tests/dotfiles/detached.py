"""Run a test's shell or editor detached from the terminal the gate runs in (#241).

An interactive `zsh -i` or `bash -i` opens /dev/tty and makes itself the terminal's foreground process group while it
runs, even with stdin and output redirected. Under `pytest -n auto` in a terminal (a mux-job window, a Rex pane) the
other workers then sit in a background group, and the next interactive shell one of them starts stops itself with
SIGTTIN, waiting for the terminal: the run hangs. run_detached() gives the process a session of its own (no
controlling terminal to take) and stdin from /dev/null unless the caller passes input; a test that needs a terminal
opens a pty it owns instead (start_new_session=True with the pty as stdin).
"""
from __future__ import annotations

import subprocess
from collections.abc import Sequence
from typing import Any


def run_detached(args: Sequence[str], **kwargs: Any) -> subprocess.CompletedProcess[Any]:
    """subprocess.run() in a new session, stdin /dev/null unless `input` or `stdin` is given."""
    if "input" not in kwargs and "stdin" not in kwargs:
        kwargs["stdin"] = subprocess.DEVNULL
    return subprocess.run(args, start_new_session=True, **kwargs)
