#!/usr/bin/env python3
"""The GPU kits' shared mux-job runner (pi-packages/pi-gpu/gpu-job.ts): the job's shell.

Split from test_pi_gpu_common.py (#174; its one-kit-home half is test_one_kit_home.py). The job's shell itself runs
under each bash here with a fake launcher: the window shows its output live, the kit log keeps it with the exit
marker, and the job ends with the launcher even when it leaves a child holding its output. No network, Azure, Vast,
Colab, Rex, Herdr or real launcher call: the launchers are fakes.
"""
from __future__ import annotations

import contextlib
import os
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

from gate_python import system_path

REPO = Path(__file__).resolve().parents[3]
COMMON = REPO / "pi-packages/pi-gpu"
MUX_LIB = REPO / "tools/mux/lib"
SECRET = "unrelated-secret-value-4711"


# The job's shell, as Pi passes it to `bash -c`.
PRINT_SCRIPT = r"""
import { pathToFileURL } from "node:url";
const { SCRIPT } = await import(pathToFileURL(process.argv[2]).href);
process.stdout.write(SCRIPT);
"""
# A launcher that prints, waits (10 s at most) until the window has shown that line, prints to stdout and stderr,
# then exits 3 leaving a child that holds its stdout and stderr for a minute (as the SSH proxy holds the log).
LIVE_LAUNCHER = r"""#!/bin/sh
echo "first line $*"
i=0; while [ ! -e "$GO" ] && [ "$i" -lt 100 ]; do sleep 0.1; i=$((i + 1)); done
[ -e "$GO" ] || { echo "the window never showed the first line"; exit 9; }
echo "second line"; echo "error line" >&2
sleep 60 & echo $! >"$HOLDER"
exit 3
"""

# mux-job's own runner (Rex and Herdr share it) with a stub record store: it runs the job on a pseudo-terminal,
# copies its output to this process's stdout (the window) and to <log> as plain text, and exits with the job's code.
MUX_RUNNER = """import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from mux_job import core
class Store:
    def update(self, *args, **changes):
        return None
class Provider:  # the provider interface's members the runner calls; no capability, no pane to find
    capabilities = frozenset()
    id_keys = ("pane",)
    def own_ids(self):
        return {}
    def sidebar_status(self, *args, **kwargs):
        return None
    def notify(self, *args, **kwargs):
        return None
    def locate(self, *args, **kwargs):
        return None
    def close_pane(self, *args, **kwargs):
        return None
class Core:  # mux-job's core as the runner reads it (core.provider, core.store)
    provider = Provider()
    store = Store()
log = core.Log(Path(sys.argv[2]), 1e6)
code = core.Runner(Core(), "colab-llm", "token", sys.argv[3:]).execute(log)
log.close()
sys.exit(code)
"""


@unittest.skipUnless(shutil.which("node"), "node reads the job's shell from the shared runner")
class JobShellTests(unittest.TestCase):
    def setUp(self) -> None:
        temporary = tempfile.TemporaryDirectory(prefix="pi-gpu-job-shell-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        printer = self.root / "print.mjs"
        printer.write_text(PRINT_SCRIPT)
        self.script = subprocess.run(["node", str(printer), str(COMMON / "gpu-job.ts")], text=True, capture_output=True,
                                     check=True, timeout=60).stdout
        self.launcher = self.root / "fake-launcher"
        self.launcher.write_text(LIVE_LAUNCHER)
        self.launcher.chmod(0o755)
        # Every bash a job may get: the one on PATH and macOS's /bin/bash 3.2.
        self.bashes = sorted({path for path in (shutil.which("bash"), "/bin/bash") if path and os.access(path, os.X_OK)})

    def run_job(self, bash: str, case: Path, snapshot: Path, log: Path, mux_log: Path | None = None):
        """Runs the job's shell with its output on a pipe (the window), or through mux-job's runner (its PTY) when
        `mux_log` is given; the test creates $GO once the window shows the launcher's first line. Returns (rc,
        window, seconds until the pipe closed)."""
        go = case / "go"
        command = [bash, "-c", self.script, "gpu colab-job", str(snapshot), str(log), "colab-llm", str(self.launcher),
                   "start", "T4"]
        if mux_log:
            command = [sys.executable, "-B", "-c", MUX_RUNNER, str(MUX_LIB), str(mux_log), *command]
        process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                   stderr=subprocess.STDOUT, env={"PATH": system_path()}, cwd=case, start_new_session=True)
        window: list[bytes] = []

        def read() -> None:
            assert process.stdout is not None
            for line in iter(process.stdout.readline, b""):
                window.append(line)
                if line.startswith(b"first line"):
                    go.touch()
        started = time.monotonic()
        reader = threading.Thread(target=read, daemon=True)
        reader.start()
        try:
            reader.join(20)
            closed = time.monotonic() - started
            rc = process.wait(5)
        except subprocess.TimeoutExpired:
            self.fail("the job did not end with its launcher")
        finally:
            # The job's process group (the shell, its follower) and the launcher's leftover child.
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(process.pid, signal.SIGKILL)
            with contextlib.suppress(FileNotFoundError, ValueError, ProcessLookupError):
                os.kill(int((case / "holder.pid").read_text()), signal.SIGKILL)
            process.wait(5)
        self.assertFalse(reader.is_alive(), "the window's pipe stayed open")
        return rc, b"".join(window).decode(), closed

    def test_the_window_follows_the_launcher_live_and_the_job_ends_with_it(self) -> None:
        self.assertTrue(self.bashes)
        for bash in self.bashes:
            for via in ("pipe", "mux-job runner"):
                with self.subTest(bash=bash, via=via):
                    case = self.root / f"{via}{bash}".replace("/", "_").replace(" ", "-")
                    case.mkdir()
                    holder = case / "holder.pid"
                    snapshot = case / "env-snapshot"
                    snapshot.write_text(f"export GO={case / 'go'}\nexport HOLDER={holder}\n"
                                        f"export SNAPSHOT_SECRET='{SECRET}'\n")
                    log, mux_log = case / "job.log", case / "mux-job.log"
                    log.write_text("a previous run\n")
                    rc, window, closed = self.run_job(bash, case, snapshot, log, mux_log if via != "pipe" else None)
                    # The launcher saw its first line in the window before going on (live, not at the end) and its
                    # exit code is the job's; the window closed although its child still held the launcher's output.
                    self.assertEqual(rc, 3, window)
                    self.assertTrue(holder.exists(), window)
                    self.assertLess(closed, 15, "the launcher's child kept the job alive")
                    shown = [window] + ([mux_log.read_text()] if via != "pipe" else [])
                    for lines in (text.splitlines() for text in shown):  # the window, mux-job's plain log
                        self.assertEqual(lines[0], f"[colab-llm] fake-launcher start: output below and in {log} "
                                                   "(Pi: /gpu colab log)")
                        self.assertEqual(sorted(lines[1:4]), ["error line", "first line start T4", "second line"])
                        self.assertEqual(lines[4:], ["[colab-llm] exit 3"])
                    # The kit log has the whole output and one exit marker, last; nothing of the snapshot is anywhere.
                    text = log.read_text()
                    self.assertEqual(sorted(text.splitlines()[:-1]), ["error line", "first line start T4", "second line"])
                    self.assertTrue(text.endswith("\n[colab-llm] exit 3\n"), text)
                    self.assertEqual(text.count("exit 3"), 1)
                    self.assertNotIn(SECRET, "".join(shown) + text)
                    self.assertFalse(snapshot.exists())

    def test_a_missing_snapshot_runs_nothing(self) -> None:
        for bash in self.bashes:
            with self.subTest(bash=bash):
                case = self.root / f"missing{bash.replace('/', '_')}"
                case.mkdir()
                log = case / "job.log"
                log.write_text("")
                rc, window, _ = self.run_job(bash, case, case / "absent", log)
                self.assertEqual((rc, window), (125, "[colab-llm] its environment snapshot is missing; not running\n"))
                self.assertEqual(log.read_text(), "")
                self.assertFalse((case / "go").exists())

    def test_a_late_writer_left_by_the_launcher_does_not_overwrite_the_exit_marker(self) -> None:
        """fable-b #3: a background child (such as the SSH master) that writes to its inherited launcher stdio after
        the launcher exits must append rather than overwrite the `[marker] exit <rc>` line in the job log."""
        late_launcher = self.root / "late-writer-launcher"
        late_launcher.write_text(
            "#!/bin/sh\n"
            'echo "ready: server up"\n'
            "(\n"
            '  i=0; while [ ! -e "$WRITE_LATE" ] && [ "$i" -lt 100 ]; do sleep 0.05; i=$((i + 1)); done\n'
            '  echo "channel 3: open failed: connect failed" >&2\n'
            '  : >"$LATE_DONE"\n'
            ") &\n"
            'echo $! >"$HOLDER"\n'
            "exit 0\n"
        )
        late_launcher.chmod(0o755)
        self.assertTrue(self.bashes)
        for bash in self.bashes:
            with self.subTest(bash=bash):
                case = self.root / f"late-writer{bash.replace('/', '_')}"
                case.mkdir()
                holder = case / "holder.pid"
                write_late = case / "write-late"
                late_done = case / "late-done"
                snapshot = case / "env-snapshot"
                snapshot.write_text(
                    f"export HOLDER={holder}\n"
                    f"export WRITE_LATE={write_late}\n"
                    f"export LATE_DONE={late_done}\n"
                )
                log = case / "job.log"
                log.write_text("")
                try:
                    result = subprocess.run(
                        [bash, "-c", self.script, "gpu azure-job", str(snapshot), str(log), "azure-llm",
                         str(late_launcher), "up"],
                        stdin=subprocess.DEVNULL, capture_output=True, text=True,
                        env={"PATH": system_path()}, cwd=case, timeout=20,
                    )
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertRegex(log.read_text(), r"(?m)^\[azure-llm\] exit 0$")
                    write_late.touch()
                    deadline = time.monotonic() + 5
                    while not late_done.exists() and time.monotonic() < deadline:
                        time.sleep(0.02)
                    self.assertTrue(late_done.exists(), "late background writer did not finish")
                finally:
                    with contextlib.suppress(FileNotFoundError, ValueError, ProcessLookupError):
                        os.kill(int(holder.read_text()), signal.SIGKILL)
                text = log.read_text()
                self.assertIn("ready: server up", text)
                self.assertIn("channel 3: open failed: connect failed", text)
                self.assertNotIn("\x00", text)
                self.assertRegex(text, r"(?m)^\[azure-llm\] exit 0$",
                                 f"late writer overwrote the exit marker in job log:\n{text!r}")


if __name__ == "__main__":
    unittest.main()
