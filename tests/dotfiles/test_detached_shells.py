"""The suite's interactive shells never take the terminal the gate runs in (#241).

An interactive zsh or bash that shares the caller's controlling terminal makes itself the terminal's foreground
process group; under `pytest -n auto` in a terminal the other workers' interactive shells then stop with SIGTTIN and the
run hangs. Here a parent that owns a pty (its session leader and foreground group, the way a pane runs the gate) runs
one real test per run helper that starts an interactive shell, with the pty as stdin and controlling terminal, and
watches the pty's foreground group the whole time: it must stay the parent's (detached.run_detached).
"""
from __future__ import annotations

import json
import os
import pty
import select
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

# One test per helper that starts an interactive shell (`-i`, `-ic`, `-lic`) without a pty of its own.
INTERACTIVE_TESTS = (
    "tests/dotfiles/test_bash_login.py::BashLoginTests::test_an_interactive_login_execs_the_home_zsh_first",
    "tests/dotfiles/test_zsh_agent_shell.py::ZshAgentShellTests::test_matrix_markers_opt_out_and_invocation_modes",
    "tests/dotfiles/test_zsh_agy_bypass.py::ZshAgyBypassTests::test_non_interactive_shells_are_unaffected",
    "tests/dotfiles/test_zsh_mise_activation.py::ZshMiseActivationTests::test_without_mise_or_opted_out_nothing_changes",
    "tests/dotfiles/test_zsh_startup.py::ZshStartupTests::test_startup_modes",
)

# Runs as the pty's session leader: makes the pty (its stdin) its controlling terminal and its group the foreground one,
# runs pytest on it (same process group), its output to a file, while a thread samples the pty's foreground group;
# writes {"exit", "own", "foreign"} as JSON.
WATCHER = r"""
import fcntl, json, os, subprocess, sys, termios, threading, time
report, log, *command = sys.argv[1:]
fcntl.ioctl(0, termios.TIOCSCTTY, 0)
own = os.getpgrp()
os.tcsetpgrp(0, own)
foreign = set()
done = threading.Event()
def sample():
    while not done.is_set():
        group = os.tcgetpgrp(0)
        if group != own:
            foreign.add(group)
        time.sleep(0.0005)
thread = threading.Thread(target=sample, daemon=True)
thread.start()
with open(log, "wb") as out:
    code = subprocess.run(command, stdout=out, stderr=subprocess.STDOUT, timeout=300).returncode
done.set()
thread.join()
if os.tcgetpgrp(0) != own:
    foreign.add(os.tcgetpgrp(0))
with open(report, "w") as handle:
    json.dump({"exit": code, "own": own, "foreign": sorted(foreign)}, handle)
"""


@unittest.skipUnless(shutil.which("zsh") and shutil.which("bash"), "needs zsh and bash")
class DetachedShellTests(unittest.TestCase):
    def test_interactive_shells_leave_the_terminal_foreground_group_alone(self) -> None:
        with tempfile.TemporaryDirectory(prefix="detached-shells-") as raw:
            report, log = Path(raw) / "report.json", Path(raw) / "pytest.log"
            command = [sys.executable, "-m", "pytest", "-q", "-p", "no:cacheprovider", "-p", "no:xdist",
                       *INTERACTIVE_TESTS]
            master, slave = pty.openpty()
            try:  # the watcher leads a session of its own, the pty's
                watcher = subprocess.Popen([sys.executable, "-c", WATCHER, str(report), str(log), *command], cwd=ROOT,
                                           stdin=slave, stdout=slave, stderr=slave, start_new_session=True)
            finally:
                os.close(slave)
            try:
                deadline = time.monotonic() + 320
                while time.monotonic() < deadline:  # drain the pty until no process holds it
                    if select.select([master], [], [], 1)[0]:
                        try:
                            if not os.read(master, 65536):
                                break
                        except OSError:  # EIO: no process holds the pty any more
                            break
                    elif watcher.poll() is not None:
                        break
                watcher.wait(timeout=max(1, deadline - time.monotonic()))
            finally:
                if watcher.poll() is None:
                    watcher.kill()
                    watcher.wait()
                os.close(master)
            self.assertTrue(report.exists(), "the watcher wrote no report")
            result = json.loads(report.read_text())
            output = log.read_text(errors="replace")
            self.assertEqual(result["exit"], 0, output[-4000:])
            self.assertIn(f"{len(INTERACTIVE_TESTS)} passed", output)
            self.assertEqual(result["foreign"], [], "a test's shell took the terminal's foreground process group")


if __name__ == "__main__":
    unittest.main()
