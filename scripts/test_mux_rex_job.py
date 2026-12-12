#!/usr/bin/env python3
"""mux-job on Rex (mux/lib/mux_rex/job.py over mux/lib/mux_job/core.py) against a fake rex CLI.

The fake records every call (and asserts `--autostart=false` when FAKE_REX_REQUIRE_AUTOSTART=1) and
keeps its sessions, windows and blocks in a JSON state file. Its `window new` really starts the
window's command (the runner) in its own session, with its output in a file; `block close` hangs that
session up, as closing a Rex window does. `events` is unexpected (mux-job wait watches its local
state files directly without spawning `rex events`). So run, the runner, wait, status, log, stop and
clean run end to end, with temporary state only.
"""
from __future__ import annotations

import base64
import contextlib
import fcntl
import json
import os
import re
import select
import shlex
import shutil
import signal
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
from collections.abc import Iterator
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
LIB = ROOT / "mux/lib"
JOB = LIB / "mux_rex/job.py"
LAUNCHER = ROOT / "mux/bin/mux-job"
SESSION = "session:01-test"
CALLER = "block:00-caller"
NO_PID = 99999999  # above any pid_max: a signal to it is ESRCH
HOUR = 3600.0
OSC = re.compile(r"\x1b\]7501;([^\x1b\x07]*)(?:\x1b\\|\x07)")
OSC9 = re.compile(r"\x1b\]9;([^\x07]*)\x07")

sys.dont_write_bytecode = True  # no __pycache__ in the repository
sys.path.insert(0, str(LIB))
sys.path.insert(0, str(ROOT / "scripts"))
import fake_rex_hygiene as hygiene  # noqa: E402
from mux_job import core as job_core  # noqa: E402
from mux_rex import job  # noqa: E402
from gate_python import system_path  # noqa: E402

FAKE_REX = hygiene.fake(r'''#!/usr/bin/env python3
import fcntl, json, os, signal, subprocess, sys, time
from pathlib import Path

STATE = Path(os.environ["FAKE_REX_STATE"])
signal.signal(signal.SIGHUP, signal.SIG_IGN)  # a runner closing its own block hangs up its group, this call too
# @fake-rex-hygiene@


def main(argv):
    raw = list(argv)
    if os.environ.get("FAKE_REX_REQUIRE_AUTOSTART") == "1" and raw[:1] != ["--autostart=false"]:
        print(f"fake rex: missing --autostart=false in {raw}", file=sys.stderr)
        return 2
    if argv[:1] == ["--autostart=false"]:
        argv = argv[1:]
    with open(STATE.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        state = json.loads(STATE.read_text())
        with open(state["log"], "a") as log:
            log.write(json.dumps(raw) + "\n")
        if argv[:1] == ["events"]:
            print(f"fake rex: unexpected events call {raw}", file=sys.stderr)
            return 2
        argv, code = strict_scope(argv, state["blocks"], state["session"])
        code = run(state, argv) if code is None else code
        # Atomically, under the lock: the test polls this file unlocked, and a truncate-then-write lets it read "".
        scratch = STATE.with_name(STATE.name + ".tmp")
        scratch.write_text(json.dumps(state))
        os.replace(scratch, STATE)
    return code


def option(argv, flag):
    return argv[argv.index(flag) + 1] if flag in argv else None


def run(state, argv):
    blocks = state["blocks"]
    if argv[:2] == ["whoami", "--json"]:
        if not os.environ.get("REX_BLOCK"):
            print("Error: no session", file=sys.stderr)
            return 1
        print(json.dumps({"session_id": state["session"], "block_id": os.environ["REX_BLOCK"]}))
        return 0
    if argv[:2] == ["window", "ls"]:
        session = option(argv, "-s")
        print(json.dumps({"windows": [w for w in state["windows"] if w["session"] == session]}))
        return 0
    if argv[:2] == ["window", "new"]:
        split = argv.index("--")
        options, command = argv[2:split], argv[split + 1:]
        session, cwd = option(options, "-s"), option(options, "-c")
        env = dict(os.environ)
        if state.get("fresh_shell"):
            env = {k: v for k, v in env.items()
                   if not k.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "GIT_CONFIG_"))}
            env["PATH"] = os.pathsep.join(
                entry for entry in env.get("PATH", "").split(os.pathsep)
                if not entry.endswith("mux_lane/shims")
            )
        rest = list(options)
        while "--env" in rest:
            at = rest.index("--env")
            key, _, value = rest[at + 1].partition("=")
            env[key] = value
            del rest[at:at + 2]
        label = [word for word in rest if not word.startswith("-") and word not in (session, cwd)][0]
        state["serial"] += 1
        block, window = f"block:{state['serial']:02d}", f"window:{state['serial']:02d}"
        env["REX_BLOCK"] = block
        out = Path(state["dir"]) / f"{block}.out"
        with open(out, "ab") as handle:
            child = subprocess.Popen(command, cwd=cwd, env=env, stdin=subprocess.DEVNULL, stdout=handle,
                                     stderr=subprocess.STDOUT, start_new_session=True)
        hygiene_register(f"pgid {child.pid}")
        blocks[block] = {"window_id": window, "session": session, "pid": child.pid, "out": str(out)}
        state["windows"].append({"window_id": window, "label": label, "session": session})
        state["pids"].append(child.pid)
        print(json.dumps({"window_id": window, "block_ids": [block], "revision": state["serial"]}))
        return 0
    if argv[:2] == ["block", "inspect"]:
        block = argv[2]
        if block not in blocks:
            print(f'Error: block target "{block}" not found', file=sys.stderr)
            return 3
        print(json.dumps({"block": {"block_id": block, "window_id": blocks[block]["window_id"]}}))
        return 0
    if argv[0] == "capture":
        block = option(argv, "-b")
        if block not in blocks:
            print(f'Error: block target "{block}" not found', file=sys.stderr)
            return 3
        text = Path(blocks[block]["out"]).read_text(errors="replace") if blocks[block].get("out") else ""
        print(text.rstrip("\n"))
        return 0
    if argv[:2] == ["block", "close"]:
        block = argv[2]
        if block not in blocks:
            print(f'Error: block target "{block}" not found', file=sys.stderr)
            return 3
        try:
            os.killpg(blocks[block]["pid"], signal.SIGHUP)
        except ProcessLookupError:
            pass
        window = blocks.pop(block)["window_id"]
        state["windows"] = [w for w in state["windows"] if w["window_id"] != window]
        return 0
    print(f"fake rex: unexpected {argv}", file=sys.stderr)
    return 2


sys.exit(main(sys.argv[1:]))
''')

# The login shell a failed job's runner execs: it says so and keeps the window busy.
FAKE_SHELL = "#!/bin/sh\necho 'fake shell idle'\nexec sleep 600\n"
FAKE_CODEX = "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_CODEX_OUT.tmp\" && mv \"$FAKE_CODEX_OUT.tmp\" \"$FAKE_CODEX_OUT\"\n"


def reports(text: str) -> list[tuple[str, str]]:
    found = []
    for body in OSC.findall(text):
        pairs = dict(pair.split("=", 1) for pair in body.split(":"))
        msg = base64.b64decode(pairs["msg"]).decode() if "msg" in pairs else ""
        found.append((pairs["state"], msg))
    return found


class SummaryTest(unittest.TestCase):
    def test_titles_carry_the_program_and_one_allowlisted_subcommand(self) -> None:
        cases = {
            ("pnpm", "test", "--", "--token=abc"): "pnpm test",
            ("env", "TOKEN=s3cret", "lane-heavy", "--wait-min", "3", "pnpm", "-F", "api", "test"): "pnpm",
            ("lane-heavy", "cargo", "build", "--release"): "cargo build",
            ("curl", "-H", "Authorization: x", "https://example.com/?key=1"): "curl",
            ("sh", "-c", "echo hunter2"): "sh",
            ("./scripts/deploy.sh", "prod", "--password", "x"): "deploy.sh",
            ("git", "push", "origin"): "git push",
            ("gh", "--token", "x"): "gh",
            ("docker", "Run"): "docker",
            ("API_KEY=x",): "command",
            ("timeout", "30", "make", "check"): "make check",
            ("https://evil/x",): "command",
            ("nice", "-n", "5", "python3", "bench.py"): "python3",
            # A valued option left dangling at the end, or `--` as its value.
            ("env", "-u"): "command",
            ("nice", "-n"): "command",
            ("timeout", "-s"): "command",
            ("lane-heavy", "--wait-min"): "command",
            ("env", "-u", "--", "git", "push"): "git push",
            ("env", "--", "git", "push"): "git push",
        }
        for command, expected in cases.items():
            with self.subTest(command=command):
                self.assertEqual(job.summarize(list(command)), expected)


class LogTextTest(unittest.TestCase):
    """The job's terminal output as the log's plain lines (mux_job.core.LogText)."""

    def feed(self, chunks: list[bytes], partial_s: float = 1.0) -> bytes:
        text = job_core.LogText(partial_s)
        out = b"".join(text.feed(chunk, now=0.0) for chunk in chunks)
        return out + text.close()

    def test_escapes_line_ends_and_carriage_returns(self) -> None:
        cases = {
            "colors and CRLF": ([b"\x1b[1;32mgreen\x1b[0m done\r\n"], b"green done\n"),
            "an escape cut between chunks": ([b"a\x1b", b"[3", b"1mb\x1b[0", b"m\n"], b"ab\n"),
            "a title (OSC, BEL or ST)": ([b"\x1b]0;ti", b"tle\x07x\x1b]2;t\x1b", b"\\y\n"], b"xy\n"),
            "CR and LF in two chunks": ([b"one\r", b"\ntwo\r\r\n"], b"one\ntwo\n"),
            "a progress bar keeps its last state": ([b"10%\r50%", b"\r100%\x1b[K\r\n"], b"100%\n"),
            "other control characters go, tabs stay": ([b"a\tb\x07\x08c\x00\n"], b"a\tbc\n"),
            "an unfinished line at the end": ([b"x\ntail"], b"x\ntail"),
            "an unfinished escape at the end": ([b"x\n\x1b[3"], b"x\n"),
        }
        for what, (chunks, expected) in cases.items():
            with self.subTest(what):
                self.assertEqual(self.feed(chunks), expected)

    def test_an_unfinished_line_reaches_the_log_after_partial_s(self) -> None:
        text = job_core.LogText(1.0)
        self.assertEqual(text.feed(b"Password: ", now=0.0), b"")
        self.assertEqual(text.tick(now=0.5), b"")
        self.assertEqual(text.tick(now=1.2), b"Password: ")
        self.assertEqual(text.feed(b"ok\n", now=2.0), b"ok\n")  # the same line, continued
        # A progress bar: one state per PARTIAL_S, each on its own line once it starts over.
        self.assertEqual(text.feed(b"1%", now=3.0) + text.tick(now=4.1), b"1%")
        self.assertEqual(text.feed(b"\r5%\r9%", now=4.5) + text.tick(now=4.6), b"")
        self.assertEqual(text.tick(now=5.6), b"\n9%")
        self.assertEqual(text.feed(b"\r100%\n", now=6.0), b"\n100%\n")


# A job that reports its terminal: whether stdout and stderr are one, the size, then every resize.
SIZE_JOB = """import os, sys, time
print('tty' if sys.stdout.isatty() and sys.stderr.isatty() else 'no tty', 'size', *os.get_terminal_size(1))
last = os.get_terminal_size(1)
for _ in range(200):
    time.sleep(0.05)
    now = os.get_terminal_size(1)
    if now != last:
        print('resized', *now)
        sys.exit(0)
    last = now
sys.exit(3)
"""
EXECUTE = """import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from mux_job import core
class Store:
    def update(self, *args, **changes):
        return None
class Backend:
    store = Store()
runner = core.Runner(Backend(), "size", "token", [sys.executable, "-c", sys.argv[3]])
log = core.Log(Path(sys.argv[2]), 1e6)
code = runner.execute(log)
log.close()
sys.exit(code)
"""


QUICK_JOBS = """import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from mux_job import core
class Store:
    def update(self, *args, **changes):
        return None
class Backend:
    store = Store()
# A loaded machine: the runner is not scheduled before the job wrote and exited.
real_select = core.select.select
def late_select(*args):
    if late:
        late.pop()
        core.time.sleep(0.2)
    return real_select(*args)
core.select.select = late_select
lost = []
for run in range(int(sys.argv[3])):
    late = [True]
    path = Path(sys.argv[2]) / f"{run}.log"
    log = core.Log(path, 1e6)
    code = core.Runner(Backend(), "quick", "token", ["sh", "-c", "echo one; echo two >&2; echo three"]).execute(log)
    log.close()
    if code or path.read_text() != "one\\ntwo\\nthree\\n":
        lost.append((run, code, path.read_text()))
print(lost)
"""


class RunnerTerminalTest(unittest.TestCase):
    def test_a_job_that_writes_and_exits_at_once_keeps_all_its_output(self) -> None:
        # macOS drops a terminal's unread output when its last writer closes: the runner holds one until it read.
        tmp = Path(tempfile.mkdtemp(prefix="mux-job-quick-"))
        self.addCleanup(shutil.rmtree, tmp, True)
        done = subprocess.run([sys.executable, "-B", "-c", QUICK_JOBS, str(LIB), str(tmp), "10"],
                              stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=120)
        self.assertEqual((done.returncode, done.stdout.splitlines()[-1:]), (0, ["[]"]), done.stderr)  # none lost

    def test_the_jobs_terminal_takes_the_windows_size_and_follows_it(self) -> None:
        tmp = Path(tempfile.mkdtemp(prefix="mux-job-pty-"))
        self.addCleanup(shutil.rmtree, tmp, True)
        window, runner_side = os.openpty()  # the job window's terminal: the runner writes to it
        job_core.set_size(runner_side, struct.pack("HHHH", 40, 120, 0, 0))
        log = tmp / "size.log"
        proc = subprocess.Popen([sys.executable, "-B", "-c", EXECUTE, str(LIB), str(log), SIZE_JOB], stdin=subprocess.DEVNULL,
                                stdout=runner_side, stderr=subprocess.PIPE, start_new_session=True)
        hygiene.register_group(proc.pid)
        self.addCleanup(hygiene.end_group, proc)
        os.close(runner_side)
        seen = b""

        def read_until(text: bytes) -> None:
            nonlocal seen
            deadline = time.monotonic() + 10
            while text not in seen and time.monotonic() < deadline:
                if select.select([window], [], [], 0.2)[0]:
                    try:
                        seen += os.read(window, 4096)
                    except OSError:
                        break
            self.assertIn(text, seen)

        read_until(b"tty size 120 40")
        job_core.set_size(window, struct.pack("HHHH", 50, 132, 0, 0))
        read_until(b"resized 132 50")
        self.assertEqual(proc.wait(timeout=10), 0, proc.stderr.read() if proc.stderr else "")
        os.close(window)
        self.assertEqual(log.read_text(), "tty size 120 40\nresized 132 50\n")

    def test_runner_detaches_job_stdin_from_outer_pty(self) -> None:
        # Regression (carbon-b F5): inside a real window PTY, Runner.execute must keep the job's stdout/stderr
        # on its own PTY while detaching the job's stdin (e.g. /dev/null), so unattended commands like
        # bootstrap.py do not see sys.stdin.isatty() == True in an unfocused job tab.
        tmp = Path(tempfile.mkdtemp(prefix="mux-job-stdin-"))
        self.addCleanup(shutil.rmtree, tmp, True)
        log = tmp / "stdin.log"
        probe = (
            "import os, pty, select, sys, time\n"
            "from pathlib import Path\n"
            "lib, log_path = sys.argv[1], Path(sys.argv[2])\n"
            "job_code = (\n"
            "    'import select, sys; '\n"
            "    'ready = bool(select.select([sys.stdin], [], [], 0.2)[0]); '\n"
            "    'eof = (sys.stdin.read() == \"\") if ready else False; '\n"
            "    'print(\"stdin_tty\", sys.stdin.isatty(), \"stdout_tty\", sys.stdout.isatty(), '\n"
            "    '\"stderr_tty\", sys.stderr.isatty(), \"eof\", eof)'\n"
            ")\n"
            "pid, master = pty.fork()\n"
            "if pid == 0:\n"
            "    sys.path.insert(0, lib)\n"
            "    from mux_job import core\n"
            "    class Store:\n"
            "        def update(self, *args, **changes): return None\n"
            "    class Backend:\n"
            "        store = Store()\n"
            "    lg = core.Log(log_path, 100000)\n"
            "    rc = core.Runner(Backend(), 'stdin', 'token', [sys.executable, '-c', job_code]).execute(lg)\n"
            "    lg.close()\n"
            "    os._exit(rc)\n"
            "deadline = time.monotonic() + 10\n"
            "while time.monotonic() < deadline:\n"
            "    if select.select([master], [], [], 0.1)[0]:\n"
            "        try:\n"
            "            if not os.read(master, 4096): break\n"
            "        except OSError:\n"
            "            break\n"
            "    wpid, status = os.waitpid(pid, os.WNOHANG)\n"
            "    if wpid:\n"
            "        break\n"
            "else:\n"
            "    os.kill(pid, 9)\n"
            "    _, status = os.waitpid(pid, 0)\n"
            "os.close(master)\n"
            "sys.exit(os.waitstatus_to_exitcode(status))\n"
        )
        done = subprocess.run([sys.executable, "-B", "-c", probe, str(LIB), str(log)],
                              stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(
            log.read_text().strip(),
            "stdin_tty False stdout_tty True stderr_tty True eof True",
            f"job inherited outer window PTY on stdin instead of detached stdin: {log.read_text()!r}",
        )

    def test_a_fast_leftover_writer_does_not_hang_the_runner(self) -> None:
        # Regression (fable-b #2): with a real outer window PTY, a fast leftover writer (`yes &`) keeps the
        # job's inner PTY continuously readable after the direct child exits; the inner drain loop must obey
        # the drain deadline (or byte cap) and hang up the job's process group instead of looping forever.
        tmp = Path(tempfile.mkdtemp(prefix="mux-job-flood-"))
        self.addCleanup(shutil.rmtree, tmp, True)
        log = tmp / "flood.log"
        pgid_file = tmp / "job.pgid"
        runner_code = (
            "import sys\n"
            "from pathlib import Path\n"
            "sys.path.insert(0, sys.argv[1])\n"
            "from mux_job import core\n"
            "pgid_path = Path(sys.argv[3])\n"
            "class Store:\n"
            "    def update(self, _name, _token, **changes):\n"
            "        if 'job_pgid' in changes:\n"
            "            pgid_path.write_text(str(changes['job_pgid']))\n"
            "        return None\n"
            "class Backend:\n"
            "    store = Store()\n"
            "lg = core.Log(Path(sys.argv[2]), 8192)\n"
            "rc = core.Runner(Backend(), 'flood', 'token', ['sh', '-c', 'yes & sleep 0.1; exit 0']).execute(lg)\n"
            "lg.close()\n"
            "sys.exit(rc)\n"
        )
        window, runner_side = os.openpty()
        proc = subprocess.Popen(
            [sys.executable, "-B", "-c", runner_code, str(LIB), str(log), str(pgid_file)],
            stdin=subprocess.DEVNULL,
            stdout=runner_side,
            stderr=subprocess.PIPE,
            start_new_session=True,
        )
        os.close(runner_side)
        hygiene.register_group(proc.pid)

        def cleanup() -> None:
            hygiene.end_group(proc)
            if pgid_file.exists():
                with contextlib.suppress(ValueError, ProcessLookupError, PermissionError):
                    os.killpg(int(pgid_file.read_text().strip()), signal.SIGKILL)

        self.addCleanup(cleanup)
        stop = threading.Event()

        def drain() -> None:
            while not stop.is_set():
                try:
                    if not os.read(window, 65536):
                        break
                except OSError:
                    break

        drainer = threading.Thread(target=drain, daemon=True)
        drainer.start()
        began = time.monotonic()
        try:
            try:
                rc = proc.wait(timeout=4.0)
            except subprocess.TimeoutExpired:
                self.fail(
                    f"mux-job runner hung draining a fast leftover writer (yes &) past {time.monotonic() - began:.1f}s"
                )
        finally:
            stop.set()
            with contextlib.suppress(OSError):
                os.close(window)
            drainer.join(timeout=2.0)

        self.assertEqual(rc, 0, proc.stderr.read().decode(errors="replace") if proc.stderr else "")
        self.assertTrue(pgid_file.exists(), "runner never recorded job_pgid")
        pgid = int(pgid_file.read_text().strip())
        deadline = time.monotonic() + 5.0
        while group_alive(pgid) and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertFalse(group_alive(pgid), "leftover fast writer's process group was not hung up")


class RexJobTest(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = hygiene.mkdtemp("mux rex job ")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.addCleanup(self.kill_spawned)
        self.state_home = self.tmp / "state"
        self.cwd = self.tmp / "project dir"
        self.cwd.mkdir()
        bin_dir = self.tmp / "bin"
        bin_dir.mkdir()
        for name, text in (("rex", FAKE_REX), ("fake-shell", FAKE_SHELL), ("codex", FAKE_CODEX)):
            (bin_dir / name).write_text(text)
            (bin_dir / name).chmod(0o755)
        self.rex, self.shell, self.bin = bin_dir / "rex", bin_dir / "fake-shell", bin_dir
        self.state = self.tmp / "rex-state.json"
        self.log = self.tmp / "rex-calls.jsonl"
        self.log.touch()
        # The caller's own block exists (an owner pane that is not gone); its PID is none that a close could signal.
        caller = {"window_id": "window:00", "session": SESSION, "pid": NO_PID}
        self.state.write_text(json.dumps({"session": SESSION, "serial": 0, "blocks": {CALLER: caller}, "windows": [],
                                          "pids": [], "dir": str(self.tmp), "log": str(self.log)}))

    def load(self) -> dict:
        # Safe unlocked: the fake replaces the state file atomically.
        return json.loads(self.state.read_text())

    @contextlib.contextmanager
    def edit_state(self) -> Iterator[dict]:
        """Change the fake's state under its lock and replace it atomically, as the fake does: a runner may be
        calling the fake at the same time."""
        with self.state.with_suffix(".lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            state = json.loads(self.state.read_text())
            yield state
            scratch = self.state.with_name(self.state.name + ".tmp")
            scratch.write_text(json.dumps(state))
            os.replace(scratch, self.state)

    def kill_spawned(self) -> None:
        for pid in self.load()["pids"]:
            hygiene.kill(pid, group=True)
        hygiene.kill_registered(hygiene.registry(), self.tmp)
        for path in (self.state_home / "mux-job/rex").glob("*.json") if (self.state_home / "mux-job/rex").is_dir() else []:
            pgid = json.loads(path.read_text()).get("job_pgid")
            if pgid:
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass

    def env(self, **extra: str) -> dict[str, str]:
        base = {"PATH": system_path(self.bin), "HOME": str(self.tmp / "home"),
                "XDG_STATE_HOME": str(self.state_home), "MUX_JOB_REX": str(self.rex),
                "FAKE_REX_STATE": str(self.state), "FAKE_REX_REQUIRE_AUTOSTART": "1",
                "SHELL": str(self.shell), "REX_BLOCK": CALLER,
                "MUX_JOB_POLL_S": "0.05", "MUX_JOB_STOP_S": "0.5", "MUX_JOB_CLOSE_DELAY_S": "0",
                "FAKE_CODEX_OUT": str(self.tmp / "codex.out"), **hygiene.env()}
        base.update(extra)
        return {key: value for key, value in base.items() if value != ""}

    def cli(self, *args: str, program: Path = JOB, timeout: float = 60, **env: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, "-B", str(program), *args], env=self.env(**env), text=True,
                              capture_output=True, check=False, timeout=timeout)

    def run_job(self, name: str, *command: str, extra: tuple[str, ...] = (), **env: str) -> subprocess.CompletedProcess[str]:
        done = self.cli("run", name, "--cwd", str(self.cwd), *extra, "--", *command, **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    def wait(self, *names: str, **env: str) -> subprocess.CompletedProcess[str]:
        done = self.cli("wait", *names, "--foreground", "--timeout-min", "1", **env)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        return done

    def raw_calls(self) -> list[list[str]]:
        return [json.loads(line) for line in self.log.read_text().splitlines() if line.strip()]

    def calls(self, *prefix: str) -> list[list[str]]:
        rows = [row[1:] if row[:1] == ["--autostart=false"] else row for row in self.raw_calls()]
        return [row for row in rows if row[:len(prefix)] == list(prefix)]

    def files(self, name: str, suffix: str) -> Path:
        return self.state_home / "mux-job/rex" / f"{name}{suffix}"

    def record(self, name: str) -> dict:
        return json.loads(self.files(name, ".json").read_text())

    def output(self, block: str) -> str:
        path = self.tmp / f"{block}.out"
        return path.read_text(errors="replace") if path.exists() else ""

    def raw_output(self, block: str) -> bytes:
        """The window's bytes, line ends unchanged."""
        path = self.tmp / f"{block}.out"
        return path.read_bytes() if path.exists() else b""

    def wait_for(self, check, timeout: float = 10.0, what: str = "condition"):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(0.05)
        self.fail(f"timed out waiting for {what}")

    def mode(self, path: Path) -> int:
        return stat.S_IMODE(path.stat().st_mode)

    def open_lane(self, lane: str, generation: str = "g1", suffix: str = ".mirror") -> Path:
        """A lane open on this machine: its mirror (or start) record in the lane state directory."""
        directory = self.state_home / "herdr-lane"
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / f"{lane}{suffix}"
        path.write_text(json.dumps({"lane": lane, "generation": generation, "pane_id": "block:lane"}))
        return path

    def fabricate(self, name: str, state: str, age_s: float, **fields: object) -> dict:
        """A finished job's record (and a log of `log_bytes`) written by hand, `age_s` after its end."""
        directory = self.state_home / "mux-job/rex"
        directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        ended = time.time() - age_s
        data = {"backend": "rex", "name": name, "token": f"t-{name}", "state": state, "summary": "sh",
                "created_at": ended - 5, "started_at": ended - 5, "ended_at": ended, "exit_code": 0 if state == "done"
                else 1, "cwd": str(self.cwd), "command": ["true"], "keep_open": False, "notify": False}
        data.update(fields)
        data = {key: value for key, value in data.items() if value is not None}
        (directory / f"{name}.json").write_text(json.dumps(data))
        (directory / f"{name}.log").write_text("x" * int(data.pop("log_bytes", 10)))  # type: ignore[call-overload]
        return data

    def open_block(self, block: str) -> None:
        """A block the fake knows as open (a job window), its PID none a close could signal."""
        with self.edit_state() as state:
            state["blocks"][block] = {"window_id": f"window:{block}", "session": SESSION, "pid": NO_PID}

    def names(self) -> list[str]:
        directory = self.state_home / "mux-job/rex"
        return sorted(path.stem for path in directory.glob("*.json"))

    # run and wait --------------------------------------------------------------------------

    def test_success_records_the_result_and_closes_its_window(self) -> None:
        started = self.run_job("build", "sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok")
        log, result = self.files("build", ".log"), self.files("build", ".result")
        self.assertIn(f"started job build: sh in window job-build (window:01, block block:01, session {SESSION})",
                      started.stdout)
        self.assertIn(f"log: {log}\nresult: {result}\n", started.stdout)
        new = self.calls("window", "new")[0]
        split = new.index("--")
        options, command = new[:split], new[split + 1:]
        self.assertEqual(options[:6], ["window", "new", "-s", SESSION, "job-build", "-c"])
        self.assertEqual(options[6], str(self.cwd.resolve()))
        for flag in ("--focus=false", "--interactive", "--json", f"MUX_JOB_REX={self.rex}",
                     f"XDG_STATE_HOME={self.state_home}", "MUX_JOB_POLL_S=0.05", "MUX_JOB_CLOSE_DELAY_S=0"):
            self.assertIn(flag, options)
        token = self.record("build")["token"]
        self.assertEqual(command, [sys.executable, "-B", str(JOB), "runner", "build", "--token", token, "--",
                                   "sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok"])
        waited = self.wait("build")
        text = result.read_text()
        self.assertEqual(waited.stdout.rstrip("\n"), text.rstrip("\n"))
        self.assertRegex(text, r"^mux-job build: exit 0 after \d+\.\d s \(sh\)\n")
        self.assertIn("last 3 lines of output:\n  compiling\n  secret=hunter2\n  ok\nRESULT: done\n", text)
        self.assertTrue(text.endswith("RESULT: done\n"))
        self.assertEqual(log.read_text(), "compiling\nsecret=hunter2\nok\n")
        self.assertEqual(self.mode(self.state_home / "mux-job/rex"), 0o700)
        for path in (log, result, self.files("build", ".json")):
            self.assertEqual(self.mode(path), 0o600, path)
        record = self.record("build")
        self.assertEqual((record["state"], record["exit_code"], record["block_id"]), ("done", 0, "block:01"))
        # Auto-close: the runner closed its own block after exit 0.
        self.wait_for(lambda: "block:01" not in self.load()["blocks"], what="the window to close")
        self.assertEqual([row[2] for row in self.calls("block", "close")], ["block:01"])
        states = reports(self.output("block:01"))
        self.assertEqual([state for state, _ in states], ["working", "done"])
        self.assertEqual(OSC9.findall(self.output("block:01")), [])  # no --notify: OSC 7501 only
        for _state, msg in states:
            self.assertNotIn("hunter2", msg)
            self.assertTrue(msg.startswith("build: sh "), msg)
        self.assertEqual(self.calls("events"), [])
        self.assertTrue(all(row[:1] == ["--autostart=false"] for row in self.raw_calls()))
        listing = self.cli("status")
        self.assertRegex(listing.stdout, r"^build\tdone \(exit 0, \d+\.\d s\)\tsh\twindow closed\t"
                                         r"owner block:00-caller\tlog: mux-job log build\n$")
        self.assertEqual((record["owner_pane"], "owner_lane" in record), (CALLER, False))
        rows = json.loads(self.cli("status", "build", "--json").stdout)["jobs"]
        self.assertEqual((rows[0]["state"], rows[0]["window_open"], rows[0]["result"]), ("done", False, str(result)))

    def test_failure_closes_its_window_after_the_error_report(self) -> None:
        self.run_job("tests", "sh", "-c", "echo 'FAILED 2 tests'; exit 3", extra=("--notify",))
        waited = self.wait("tests")
        self.assertIn("mux-job tests: exit 3 after", waited.stdout)
        self.assertTrue(waited.stdout.endswith("  FAILED 2 tests\nRESULT: BLOCKED exit 3\n"), waited.stdout)
        # The runner reports the error (OSC 7501, and OSC 9 with --notify), then closes its own window.
        self.wait_for(lambda: "block:01" not in self.load()["blocks"], what="the failed job's window to close")
        self.assertEqual([row[2] for row in self.calls("block", "close")], ["block:01"])
        out = self.output("block:01")
        self.assertEqual([state for state, _ in reports(out)], ["working", "error"])
        self.assertIn("tests: sh failed at", reports(out)[1][1])
        self.assertEqual(len(OSC9.findall(out)), 1)
        self.assertIn("closing this window (the log and result stay: mux-job log tests)", out)
        self.assertLess(out.index("\x1b]7501;state=error"), out.index("closing this window"))
        self.assertNotIn("fake shell idle", out)
        self.assertTrue(self.files("tests", ".log").exists() and self.files("tests", ".result").exists())
        self.assertRegex(self.cli("status", "tests").stdout, r"^tests\tfailed \(exit 3, .*\)\tsh\twindow closed\t")
        cleaned = self.cli("clean")
        self.assertEqual(cleaned.returncode, 0, cleaned.stderr)
        self.assertEqual(cleaned.stdout, "tests: failed; no window; removed tests.log, tests.result, tests.json\n")
        self.assertEqual(self.cli("status").stdout, "")

    def test_keep_open_keeps_a_failed_window(self) -> None:
        self.run_job("tests", "sh", "-c", "exit 3", extra=("--keep-open",))
        self.assertIn("RESULT: BLOCKED exit 3", self.wait("tests").stdout)
        self.wait_for(lambda: "fake shell idle" in self.output("block:01"), what="the login shell")
        self.assertIn("block:01", self.load()["blocks"])
        self.assertEqual(self.calls("block", "close"), [])
        self.assertIn("this window stays open (--keep-open; close it: mux-job clean tests)", self.output("block:01"))
        self.assertRegex(self.cli("status", "tests").stdout, r"^tests\tfailed \(exit 3, .*\)\tsh\twindow open\t")
        cleaned = self.cli("clean", "tests")
        self.assertEqual(cleaned.stdout, "tests: failed; window closed; removed tests.log, tests.result, tests.json\n")
        self.assertNotIn("block:01", self.load()["blocks"])

    def test_keep_open_and_clean_keep_files(self) -> None:
        self.run_job("docs", "true", extra=("--keep-open",))
        self.wait("docs")
        self.wait_for(lambda: "fake shell idle" in self.output("block:01"), what="the login shell")
        self.assertIn("block:01", self.load()["blocks"])
        cleaned = self.cli("clean", "docs", "--keep-files")
        self.assertEqual(cleaned.stdout, "docs: done; window closed; files kept\n")
        self.assertTrue(self.files("docs", ".result").exists())

    def test_a_running_job_is_refused_and_a_finished_one_replaced(self) -> None:
        gate = self.tmp / "gate"
        self.run_job("api", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done; exit 1",
                     extra=("--keep-open",))
        again = self.cli("run", "api", "--", "true")
        self.assertEqual(again.returncode, 1)
        self.assertIn("api is still", again.stderr)
        self.assertIn("mux-job stop api", again.stderr)
        gate.touch()
        self.wait("api")
        self.wait_for(lambda: "fake shell idle" in self.output("block:01"), what="the login shell")
        replaced = self.run_job("api", "sh", "-c", "echo second")
        self.assertIn("(closed the window of its previous run, failed)", replaced.stdout)
        self.assertNotIn("block:01", self.load()["blocks"])
        self.assertIn("  second\nRESULT: done", self.wait("api").stdout)

    def test_a_stray_window_with_the_label_is_refused(self) -> None:
        with self.edit_state() as state:
            state["windows"].append({"window_id": "window:77", "label": "job-web", "session": SESSION})
        done = self.cli("run", "web", "--", "true")
        self.assertEqual(done.returncode, 1)
        self.assertIn("window window:77 is labeled job-web but mux-job has no record of it", done.stderr)
        self.assertFalse(self.files("web", ".json").exists())

    def test_wait_on_several_reports_the_first_and_the_rest(self) -> None:
        gate = self.tmp / "gate"
        self.run_job("fast", "sh", "-c", "echo quick")
        self.run_job("slow", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
        waited = self.wait("fast", "slow")
        self.assertIn("mux-job fast: exit 0", waited.stdout)
        self.assertTrue(waited.stdout.endswith("Still running: slow; wait on them: mux-job wait slow\n"), waited.stdout)
        timed = self.cli("wait", "slow", "--foreground", "--timeout-min", "0.005")
        self.assertEqual(timed.returncode, 0)
        self.assertIn("mux-job wait: slow still running after 0.005 min.", timed.stdout)
        gate.touch()
        self.assertIn("mux-job slow: exit 0", self.wait("slow").stdout)

    def test_wait_watches_state_file_without_rex_events_kqueue_and_stat_poll(self) -> None:
        self.assertFalse(hasattr(job.core, "LineEvents"))
        for label, extra_env in (("native", {}), ("stat-poll", {"MUX_JOB_WAIT_STAT_POLL": "1"})):
            with self.subTest(mode=label):
                gate = self.tmp / f"gate-{label}"
                name = f"ev-{label}"
                self.run_job(name, "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
                waiter = subprocess.Popen([sys.executable, "-B", str(JOB), "wait", name, "--foreground"],
                                          env=self.env(MUX_JOB_POLL_S="30", **extra_env), text=True,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
                self.addCleanup(hygiene.end_group, waiter)
                time.sleep(0.5)  # waiter is parked on its state-file watcher (backstop is 5 s, poll 30 s)
                self.assertEqual(children(waiter.pid), [], "mux-job wait must spawn 0 child processes")
                began = time.monotonic()
                gate.touch()
                out, err = waiter.communicate(timeout=20)
                elapsed = time.monotonic() - began
                self.assertEqual(waiter.returncode, 0, err)
                self.assertLess(elapsed, 2.0, f"{label} watcher should wake well before the 5 s backstop")
                self.assertIn(f"mux-job {name}: exit 0", out, err)
                self.assertEqual(self.calls("events"), [])
                self.assertTrue(all(row[:1] == ["--autostart=false"] for row in self.raw_calls()))

    def test_state_file_watcher_atomic_os_replace_kqueue_and_forced_poll(self) -> None:
        directory = self.state_home / "mux-job/rex"
        directory.mkdir(parents=True, mode=0o700)
        record = directory / "atomic.json"
        record.write_text(json.dumps({"state": "running"}) + "\n")
        expected_native = "kqueue" if hasattr(select, "kqueue") else "poll"
        for force_poll, expected_mode in ((False, expected_native), (True, "poll")):
            with self.subTest(force_poll=force_poll, mode=expected_mode):
                watcher = job.StateFileWatcher(directory, ["atomic"], force_poll=force_poll)
                self.addCleanup(watcher.close)
                self.assertEqual(watcher.mode, expected_mode)
                self.assertFalse(watcher.needs_keys)

                def replace_record() -> None:
                    time.sleep(0.1)
                    temp = directory / ".atomic.json.tmp"
                    temp.write_text(json.dumps({"state": "done", "ts": time.time()}) + "\n")
                    os.replace(temp, record)

                thread = threading.Thread(target=replace_record, daemon=True)
                thread.start()
                began = time.monotonic()
                woke = watcher.next(set(), 5.0)
                elapsed = time.monotonic() - began
                thread.join(5)
                self.assertTrue(woke, "atomic os.replace must wake the watcher")
                bound = 0.8 if expected_mode == "kqueue" else 1.2
                self.assertLess(elapsed, bound, f"{expected_mode} woke in {elapsed:.3f}s")
                watcher.close()

    def test_notify_emits_osc9_and_osc7501_without_lane_guard(self) -> None:
        # Finish (exit 0): OSC 9 + OSC 7501, no secrets, no lane-guard / notices.jsonl needed.
        self.run_job("oknote", "sh", "-c", "echo 'secret=hunter2'; echo done", extra=("--notify",))
        self.wait("oknote")
        self.wait_for(lambda: "block:01" not in self.load()["blocks"], what="oknote window to close")
        out_ok = self.output("block:01")
        self.assertEqual([state for state, _ in reports(out_ok)], ["working", "done"])
        osc9_ok = OSC9.findall(out_ok)
        self.assertEqual(len(osc9_ok), 1, out_ok)
        self.assertIn("oknote: sh finished at", osc9_ok[0])
        self.assertNotIn("hunter2", osc9_ok[0])
        self.assertFalse((self.state_home / "herdr-lane/notices.jsonl").exists())

        # Failure (non-zero exit): OSC 9 + OSC 7501, no secrets.
        self.run_job("failnote", "sh", "-c", "echo 'secret=hunter2'; exit 4", extra=("--notify",))
        self.wait("failnote")
        self.wait_for(lambda: "block:02" not in self.load()["blocks"], what="failnote window to close")
        out_fail = self.output("block:02")
        self.assertEqual([state for state, _ in reports(out_fail)], ["working", "error"])
        osc9_fail = OSC9.findall(out_fail)
        self.assertEqual(len(osc9_fail), 1, out_fail)
        self.assertIn("failnote: sh failed at", osc9_fail[0])
        self.assertIn("exit 4", osc9_fail[0])
        self.assertNotIn("hunter2", osc9_fail[0])

        # Deliberate stop on a --notify job stays quiet (clear only, no OSC 9).
        self.run_job("stopnote", "sleep", "600", extra=("--notify",))
        self.wait_for(lambda: self.record("stopnote").get("job_pgid"), what="stopnote pgid")
        self.assertEqual(self.cli("stop", "stopnote").returncode, 0)
        out_stop = self.output("block:03")
        self.assertEqual([state for state, _ in reports(out_stop)], ["working", "clear"])
        self.assertEqual(OSC9.findall(out_stop), [])

        # osc9() strips control characters and caps length at 400 chars.
        encoded = job.osc9("note:\tline1\n" + "x" * 500)
        self.assertTrue(encoded.startswith("\x1b]9;") and encoded.endswith("\x07"))
        payload = OSC9.fullmatch(encoded)
        assert payload is not None
        self.assertLessEqual(len(payload.group(1)), 400)
        self.assertFalse(re.search(r"[\x00-\x1f\x7f-\x9f]", payload.group(1)))

    def test_stop_reads_record_first_with_zero_rex_calls_when_already_done_or_stopped(self) -> None:
        directory = self.state_home / "mux-job/rex"
        directory.mkdir(parents=True, mode=0o700)
        cases = (
            ("already-done", {"state": "done", "exit_code": 0, "block_id": "block:91"}),
            ("already-stopped", {"state": "stopped", "exit_code": 143, "stopped_at": time.time() - 5,
                                 "block_id": "block:92"}),
            ("stopped-at-mark", {"state": "running", "stopped_at": time.time() - 5, "runner_pid": None,
                                 "block_id": "block:93"}),
            ("dead-runner", {"state": "running", "runner_pid": 999999, "block_id": "block:94"}),
        )
        for name, extra in cases:
            with self.subTest(name=name):
                record = {"backend": "rex", "name": name, "token": "deadbeef", "session_id": SESSION,
                          "window_id": "window:99", "cwd": str(self.cwd), "command": ["true"], "summary": "true",
                          "keep_open": False, "created_at": time.time() - 10, **extra}
                (directory / f"{name}.json").write_text(json.dumps(record))
                before = len(self.raw_calls())
                done = self.cli("stop", name)
                self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
                self.assertIn("already ", done.stdout)
                self.assertEqual(len(self.raw_calls()), before, f"stop {name} must not call rex")

    def test_wait_modes_refusal_and_codex_thread(self) -> None:
        self.run_job("unit", "true")
        missing = self.cli("wait", "unit", CLAUDE_CODE_SESSION_ID="", CODEX_THREAD_ID="")
        self.assertEqual(missing.returncode, 2)
        self.assertIn("no Codex thread", missing.stderr)
        implied = self.cli("wait", "unit", "--timeout-min", "1", CLAUDE_CODE_SESSION_ID="s1")
        self.assertEqual(implied.returncode, 0, implied.stderr)
        self.assertIn("RESULT: done", implied.stdout)
        command = f"{shlex.quote(sys.executable)} -B {shlex.quote(str(JOB))} wait unit --foreground & wait"
        refused = subprocess.run(["sh", "-c", command], env=self.env(), text=True, capture_output=True, timeout=30)
        self.assertIn("refused: this runs as `... &`", refused.stderr)
        self.assertNotIn("RESULT", refused.stdout)
        # `LANE_ASYNC_OK=1 mux-job wait` skips the check on Rex (the launcher maps no names there), as does
        # its alias HERDR_LANE_ASYNC_OK; the neutral name wins when both are set.
        launched = f"{shlex.quote(sys.executable)} -B {shlex.quote(str(LAUNCHER))} wait unit --foreground & wait"
        for names, skipped in (({"LANE_ASYNC_OK": "1"}, True), ({"HERDR_LANE_ASYNC_OK": "1"}, True),
                               ({"LANE_ASYNC_OK": "0", "HERDR_LANE_ASYNC_OK": "1"}, False)):
            with self.subTest(names=names):
                done = subprocess.run(["sh", "-c", launched], env=self.env(MUX_BACKEND="rex", **names), text=True,
                                      capture_output=True, timeout=30)
                if skipped:
                    self.assertIn("RESULT: done", done.stdout, done.stderr)
                    self.assertNotIn("refused", done.stderr)
                else:
                    self.assertIn("refused: this runs as `... &`", done.stderr)
                    self.assertIn("LANE_ASYNC_OK=1, alias HERDR_LANE_ASYNC_OK=1, skips this check", done.stderr)
                    self.assertNotIn("RESULT", done.stdout)
        unknown = self.cli("wait", "nope", "--foreground")
        self.assertEqual(unknown.returncode, 1)
        self.assertIn("no job named nope", unknown.stderr)
        armed = self.cli("wait", "unit", "--thread", "thread-9")
        self.assertEqual(armed.returncode, 0, armed.stderr)
        self.assertIn("armed: mux-job wait unit wakes Codex thread thread-9", armed.stdout)
        out = self.tmp / "codex.out"
        self.wait_for(out.exists, what="codex queue")
        words = out.read_text().splitlines()
        self.assertEqual(words[:4], ["queue", "--thread", "thread-9", "--message"])
        self.assertIn("RESULT: done", out.read_text())

    # status, log, stop ---------------------------------------------------------------------

    def test_stop_kills_the_process_group_and_closes_the_window(self) -> None:
        marker = self.tmp / "child.pid"
        # `exec sleep`, not `wait`: macOS's /bin/sh (bash) can see its background child die of the group's SIGTERM
        # and return 0 from `wait` before it acts on its own SIGTERM, so the job would end "stopped (exit 0)".
        self.run_job("server", "sh", "-c", f"sleep 600 & echo $! > {shlex.quote(str(marker))}; exec sleep 600")
        self.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the job to start")
        self.wait_for(lambda: self.record("server").get("job_pgid"), what="the job's process group")
        grandchild = int(marker.read_text())
        self.assertRegex(self.cli("status", "server").stdout, r"^server\trunning \(.*\)\tsh\twindow open\towner "
                                                                    r"block:00-caller\twait: ")
        done = self.cli("stop", "server")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertRegex(done.stdout, r"^server: stopped \(exit 143\); window closed; log ")
        record = self.record("server")
        self.assertEqual((record["state"], record["exit_code"]), ("stopped", 143))
        self.assertTrue(self.files("server", ".result").read_text().endswith("RESULT: BLOCKED exit 143\n"))
        self.wait_for(lambda: not alive(grandchild), what="the background child to die with its group")
        self.assertNotIn("block:01", self.load()["blocks"])
        self.assertEqual([state for state, _ in reports(self.output("block:01"))], ["working", "clear"])
        self.assertIn("already stopped", self.cli("stop", "server").stdout)

    def test_stop_kills_a_grandchild_that_ignores_sigterm(self) -> None:
        # The direct child dies on SIGTERM, a member of its group ignores it.
        marker = self.tmp / "gc.pid"
        ignorer = f"{shlex.quote(sys.executable)} -c 'import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); time.sleep(600)'"
        self.run_job("stubborn", "sh", "-c", f"{ignorer} >/dev/null 2>&1 & echo $! > {shlex.quote(str(marker))}; wait")
        self.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the grandchild")
        pgid = self.wait_for(lambda: self.record("stubborn").get("job_pgid"), what="the job's process group")
        grandchild = int(marker.read_text())
        self.assertEqual(os.getpgid(grandchild), pgid)
        time.sleep(0.3)  # the grandchild has set its SIGTERM handler
        done = self.cli("stop", "stubborn", MUX_JOB_STOP_S="0.3")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.wait_for(lambda: not alive(grandchild), timeout=5, what="SIGKILL to reach the grandchild")
        self.assertEqual(self.record("stubborn")["state"], "stopped")

    def test_a_caught_stop_or_hangup_is_never_result_done(self) -> None:
        # The job traps the signal and exits 0.
        self.run_job("graceful", "sh", "-c", "trap 'exit 0' TERM; echo up; while :; do sleep 0.05; done")
        self.wait_for(lambda: "up" in self.files("graceful", ".log").read_text(), what="the job to start")
        self.assertEqual(self.cli("stop", "graceful").returncode, 0)
        record = self.record("graceful")
        self.assertEqual((record["state"], record["exit_code"]), ("stopped", 0))
        self.assertTrue(self.files("graceful", ".result").read_text().endswith("RESULT: BLOCKED stopped (exit 0)\n"))
        self.assertEqual([state for state, _ in reports(self.output("block:01"))], ["working", "clear"])
        self.run_job("hup", "sh", "-c", "trap 'exit 0' HUP; echo up; while :; do sleep 0.05; done")
        self.wait_for(lambda: "up" in self.files("hup", ".log").read_text(), what="the job to start")
        closed = subprocess.run([str(self.rex), "--autostart=false", "block", "close", "block:02"], env=self.env(),
                                capture_output=True, text=True, timeout=30)
        self.assertEqual(closed.returncode, 0, closed.stderr)
        waited = self.wait("hup")
        self.assertTrue(waited.stdout.endswith("RESULT: BLOCKED gone (exit 0)\n"), waited.stdout)
        self.assertEqual(self.record("hup")["state"], "gone")
        self.assertNotIn("done", [state for state, _ in reports(self.output("block:02"))])

    def test_stop_escalates_on_a_group_the_runner_names_after_the_stop_read_the_record(self) -> None:
        # The race (shared core): the runner records job_pgid just after `stop` read the record without it. The
        # group ignores SIGTERM and SIGHUP; the stop still kills it.
        directory = self.state_home / "mux-job/rex"
        directory.mkdir(parents=True, mode=0o700)
        path = directory / "race.json"
        path.write_text(json.dumps({"backend": "rex", "name": "race", "token": "abad1dea", "session_id": SESSION,
                                    "block_id": None, "window_id": None, "cwd": str(self.cwd), "command": ["sh"],
                                    "summary": "sh", "keep_open": False, "state": "running",
                                    "created_at": time.time() - 2, "started_at": time.time() - 1,
                                    "runner_pid": os.getpid()}))
        path.chmod(0o600)
        pid = stubborn_group()
        named = threading.Event()

        def runner_names_the_group() -> None:
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                data = json.loads(path.read_text())
                if data.get("stopping_at"):
                    data["job_pgid"] = pid
                    temp = path.with_suffix(".tmp")
                    temp.write_text(json.dumps(data))
                    temp.replace(path)
                    named.set()
                    return
                time.sleep(0.01)

        thread = threading.Thread(target=runner_names_the_group, daemon=True)
        thread.start()
        done = self.cli("stop", "race", MUX_JOB_STOP_S="0.3")
        thread.join(5)
        self.assertTrue(named.is_set())
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        deadline = time.monotonic() + 5
        while alive(pid) and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertFalse(alive(pid), "SIGKILL reached the late-named group")
        self.assertEqual(self.record("race")["state"], "stopped")

    def test_stop_before_the_runner_starts_runs_nothing_and_records_the_stop(self) -> None:
        # Stop on a starting job, then the runner comes up late.
        token = "feedc0de"
        directory = self.state_home / "mux-job/rex"
        directory.mkdir(parents=True, mode=0o700)
        record = {"backend": "rex", "name": "early", "token": token, "session_id": SESSION, "block_id": None,
                  "window_id": None, "cwd": str(self.cwd), "command": ["sh"], "summary": "sh", "keep_open": False,
                  "created_at": time.time() - 2, "state": "starting"}
        (directory / "early.json").write_text(json.dumps(record))
        stopped = self.cli("stop", "early")
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertIn("early: stopped (exit 143)", stopped.stdout)
        row = json.loads(self.cli("status", "early", "--json").stdout)["jobs"][0]
        self.assertEqual((row["state"], row["exit_code"]), ("stopped", 143))
        self.assertGreaterEqual(row["duration_s"], 1.0)
        self.assertRegex(self.cli("status", "early").stdout, r"^early\tstopped \(exit 143, \d+\.\d s\)")
        marker = self.tmp / "ran"
        late = self.cli("runner", "early", "--token", token, "--", "sh", "-c", f"touch {shlex.quote(str(marker))}",
                        REX_BLOCK="")
        self.assertEqual(late.returncode, 143, late.stdout + late.stderr)
        self.assertIn("stopped by mux-job stop before it started; not running it", late.stdout)
        self.assertFalse(marker.exists())
        after = self.record("early")
        self.assertEqual((after["state"], after["exit_code"]), ("stopped", 143))
        self.assertIsNone(after.get("runner_pid"))
        self.assertTrue(self.files("early", ".result").read_text().endswith("RESULT: BLOCKED exit 143\n"))

    def test_the_job_writes_to_a_terminal_colors_in_the_window_plain_lines_in_the_log(self) -> None:
        # Python block-buffers a pipe: on its terminal it prints line by line, its lines come while it runs.
        script = ("import os, sys, time\n"
                  "print('\\x1b[1;32mgreen\\x1b[0m' if sys.stdout.isatty() and sys.stderr.isatty() else 'no tty')\n"
                  "print('size', *os.get_terminal_size(1))\n"
                  "print('NO_COLOR=' + os.environ.get('NO_COLOR', '(unset)'))\n"
                  "print('pagers', os.environ.get('PAGER'), os.environ.get('GIT_PAGER'))\n"
                  "print('progress 10%\\rprogress 100%')\n"
                  "print('on stderr', file=sys.stderr)\n"
                  "time.sleep(600)\n")
        self.run_job("tty", sys.executable, "-c", script, NO_COLOR="1", PAGER="less", GIT_PAGER="less")
        window = self.record("tty")['block_id']
        self.wait_for(lambda: "on stderr" in self.output(window), what="the job's output in its window")
        # Unchanged: the colors, the terminal's CRLF, the progress bar's CR.
        raw = self.raw_output(window)
        self.assertIn(b"\x1b[1;32mgreen\x1b[0m\r\n", raw)
        self.assertIn(b"progress 10%\rprogress 100%\r\n", raw)
        expected = "green\nsize 80 24\nNO_COLOR=1\npagers cat cat\nprogress 100%\non stderr\n"
        log = self.files("tty", ".log")
        self.wait_for(lambda: log.read_text() == expected, what=f"the plain log, now {log.read_text()!r}")
        self.assertEqual(self.cli("log", "tty", "--lines", "2").stdout, "progress 100%\non stderr\n")
        self.assertEqual(self.cli("stop", "tty").returncode, 0)
        self.assertEqual(self.record("tty")["state"], "stopped")
        self.assertIn("  progress 100%\n  on stderr\nRESULT: BLOCKED exit 143", self.files("tty", ".result").read_text())

    def test_a_grandchild_writing_to_stdout_does_not_hold_the_runner(self) -> None:
        # The direct child exits, a grandchild keeps writing to the pipe.
        self.run_job("chatty", "sh", "-c", "(while :; do echo tick; sleep 0.05; done) & echo started; exit 0")
        began = time.monotonic()
        waited = self.wait("chatty")
        self.assertLess(time.monotonic() - began, 10.0)
        self.assertTrue(waited.stdout.endswith("RESULT: done\n"), waited.stdout)
        # Its terminal went away with the runner: the grandchild still writing to it hung up.
        pgid = self.record("chatty")["job_pgid"]
        self.wait_for(lambda: not group_alive(pgid), what="the grandchild's hangup")
        self.assertEqual(self.record("chatty")["state"], "done")

    def test_reused_runner_pid_is_gone_and_stop_never_signals_unrelated_group(self) -> None:
        # Regression (fable-b #5): after a reboot or killed runner, a stale running record whose runner_pid
        # and job_pgid were reused by an unrelated process must report state `gone`, never signal that
        # process group on `stop`, be prunable when expired, and not block `run` from reusing the name.
        self.run_job("stale", "sleep", "600")
        old_pgid = self.wait_for(lambda: self.record("stale").get("job_pgid"), what="stale job pgid")
        rec = self.record("stale")
        old_runner = rec["runner_pid"]
        # Positive control: while the real runner is alive, the job is running and cannot be replaced.
        refused = self.cli("run", "stale", "--cwd", str(self.cwd), "--", "true")
        self.assertNotEqual(refused.returncode, 0)

        # Simulate a killed runner / reboot: kill the real processes without running `stop`.
        for target_pid in (old_pgid, old_runner):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(target_pid, signal.SIGKILL)
        self.wait_for(lambda: not alive(old_runner) and not group_alive(old_pgid), what="old job exit")

        unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)
        hygiene.register_group(unrelated.pid)
        self.addCleanup(hygiene.end_group, unrelated)

        old_ts = time.time() - 10 * 86400
        lstart_re = re.compile(r"^[A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \d{4}$")
        for key, value in list(rec.items()):
            if isinstance(value, str) and lstart_re.match(value.strip()):
                rec[key] = "Thu Jan  1 00:00:00 1970"
        rec.update(runner_pid=unrelated.pid, job_pgid=unrelated.pid, started_at=old_ts,
                   created_at=old_ts, state="running")
        self.files("stale", ".json").write_text(json.dumps(rec))

        status = self.cli("status", "--json")
        self.assertEqual(status.returncode, 0, status.stdout + status.stderr)
        rows = {row["name"]: row for row in json.loads(status.stdout)["jobs"]}
        self.assertEqual(rows["stale"]["state"], "gone", f"reused PID misreported as {rows['stale']['state']!r}")

        stopped = self.cli("stop", "stale")
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertIsNone(unrelated.poll(), "mux-job stop killed an unrelated process group via reused PID")

        pruned = self.cli("prune", "--dry-run")
        self.assertEqual(pruned.returncode, 0, pruned.stdout + pruned.stderr)
        self.assertIn("stale: gone", pruned.stdout, f"expired reused-PID job was not prunable: {pruned.stdout!r}")

        # Remove the old fake block/window (post-reboot state) and verify `run` can reuse the name.
        with self.edit_state() as state:
            state["blocks"].pop(rec["block_id"], None)
            state["windows"] = [w for w in state["windows"] if w["window_id"] != rec["window_id"]]
        replaced = self.cli("run", "stale", "--cwd", str(self.cwd), "--", "true")
        self.assertEqual(replaced.returncode, 0, replaced.stdout + replaced.stderr)
        self.wait("stale")
        self.assertIsNone(unrelated.poll(), "unrelated process group must remain alive throughout")

    def test_wait_foreground_ends_cleanly_on_a_signal_with_zero_children(self) -> None:
        # SIGTERM, SIGINT and SIGHUP end the wait cleanly without spawning rex events or touching the job.
        self.run_job("long", "sleep", "600")
        for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            with self.subTest(signal=signum.name):
                ready = self.tmp / f"waiter-{signum.name}.ready"
                waiter_script = (
                    "import os, signal, sys\n"
                    f"sys.path.insert(0, {str(LIB)!r})\n"
                    "from mux_rex import job\n"
                    "real_signal = signal.signal\n"
                    "seen = set()\n"
                    "targets = {signal.SIGTERM, signal.SIGINT, signal.SIGHUP}\n"
                    "def observe(signum, handler):\n"
                    "    previous = real_signal(signum, handler)\n"
                    "    if signum in targets:\n"
                    "        seen.add(signum)\n"
                    "        if seen == targets:\n"
                    "            with open(os.environ['MUX_JOB_WAIT_READY'], 'w') as marker:\n"
                    "                marker.write('ready')\n"
                    "    return previous\n"
                    "signal.signal = observe\n"
                    "sys.exit(job.main(['wait', 'long', '--foreground']))\n"
                )
                waiter = subprocess.Popen([sys.executable, "-B", "-c", waiter_script],
                                          env=self.env(MUX_JOB_POLL_S="30", MUX_JOB_WAIT_READY=str(ready)),
                                          text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                          start_new_session=True)
                self.addCleanup(hygiene.end_group, waiter)
                self.wait_for(lambda: ready.exists(), timeout=10, what="waiter's signal handlers")
                os.kill(waiter.pid, signum)
                out, err = waiter.communicate(timeout=20)
                self.assertEqual(waiter.returncode, 0, err)
                self.assertIn(f"stopped by {signum.name}; the jobs were not touched", out)
        self.assertEqual(self.record("long")["state"], "running")
        self.assertEqual(self.calls("events"), [])

    def test_ctrl_c_reaches_the_job(self) -> None:
        # The fake window has no terminal: SIGINT to the job's group stands in for Ctrl-C typed there.
        # The runner must not leave SIGINT ignored in the job (an ignored signal survives exec).
        self.run_job("hold", "sleep", "600")
        pgid = self.wait_for(lambda: self.record("hold").get("job_pgid"), what="the job's process group")
        os.killpg(pgid, signal.SIGINT)
        self.assertIn("RESULT: BLOCKED exit 130", self.wait("hold").stdout)
        self.assertEqual(self.record("hold")["state"], "failed")

    def test_log_lines_and_cap(self) -> None:
        script = "i=0; while [ $i -lt 400 ]; do echo \"line $i $(printf '%040d' 0)\"; i=$((i+1)); done"
        self.run_job("big", "sh", "-c", script, MUX_JOB_LOG_MAX_BYTES="8192")
        self.wait("big")
        log, older = self.files("big", ".log"), self.files("big", ".log.1")
        self.assertTrue(older.exists())
        self.assertLessEqual(log.stat().st_size + older.stat().st_size, 8192 + 200)
        self.assertEqual((self.mode(log), self.mode(older)), (0o600, 0o600))
        self.assertTrue(log.read_text().startswith("[mux-job: earlier output is in big.log.1; older output was dropped]\n"))
        tail = self.cli("log", "big", "--lines", "2")
        self.assertEqual([line.split()[1] for line in tail.stdout.splitlines()], ["398", "399"])
        self.assertIn("RESULT: done", self.files("big", ".result").read_text())

    def test_tails_reach_into_the_rotated_log(self) -> None:
        # Rotated just before the end, the log holds the marker and two lines.
        script = ("import os, time; os.write(1, b''.join(b'line %03d %030d\\n' % (i, 0) for i in range(100))); "
                  "time.sleep(0.5); os.write(1, b'tail %055d\\n' % 1 + b'tail %055d\\n' % 2)")
        self.run_job("rot", sys.executable, "-c", script, MUX_JOB_LOG_MAX_BYTES="8192")
        self.wait("rot")
        log = self.files("rot", ".log").read_text().splitlines()
        self.assertEqual(len(log), 3, log)
        self.assertTrue(log[0].startswith("[mux-job: earlier output is in rot.log.1"))
        result = self.files("rot", ".result").read_text()
        self.assertIn("last 20 lines of output:\n  line 083 ", result)
        self.assertIn("  line 099 ", result)
        tail = self.cli("log", "rot", "--lines", "5").stdout.splitlines()
        self.assertEqual([line.split()[:2] for line in tail[:2]], [["line", "098"], ["line", "099"]])
        self.assertEqual(len(tail), 5)
        self.assertEqual(len(self.cli("log", "rot", "--lines", "0").stdout.splitlines()), 103)

    def test_wait_log_is_private(self) -> None:
        # A failed codex queue logs to wait.log, 0600 like the other state files.
        code = (f"import os, sys; os.umask(0o022); sys.path.insert(0, {str(LIB)!r}); from mux_rex import job; "
                "job.JobCore(job.Rex()).wake_codex('thread-1', 'outcome')")
        subprocess.run([sys.executable, "-B", "-c", code], env=self.env(PATH="/nonexistent"), check=True, timeout=60)
        wait_log = self.state_home / "mux-job/rex/wait.log"
        self.assertIn("codex queue --thread thread-1 failed", wait_log.read_text())
        self.assertEqual(self.mode(wait_log), 0o600)

    def test_a_codex_wake_that_fails_is_an_osc9_notice_and_never_spooled(self) -> None:
        # The lane guard is retired: nothing reads notices.jsonl, so nothing writes it; the notice goes to the caller's
        # terminal, and wait.log keeps it either way.
        import fcntl
        code = (f"import sys; sys.path.insert(0, {str(LIB)!r}); from mux_rex import job; "
                "job.JobCore(job.Rex()).wake_codex('thread-1', 'outcome line')")
        spool = self.state_home / "herdr-lane/notices.jsonl"
        master, slave = os.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        subprocess.run([sys.executable, "-B", "-c", code], env=self.env(PATH="/nonexistent",
                       MUX_NOTICE_TTY=os.ttyname(slave)), check=True, timeout=60)
        self.assertTrue(select.select([master], [], [], 5)[0])
        self.assertIn(b"\x1b]9;mux-job wait could not wake Codex thread thread-1: outcome line\x07",
                      os.read(master, 4096))
        self.assertFalse(spool.exists())
        # Not even when an older guard's lock is held (an installed copy left running until it is stopped).
        lock = self.state_home / "lane-guard/lock"
        lock.parent.mkdir(parents=True, exist_ok=True)
        with lock.open("a+") as handle:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            subprocess.run([sys.executable, "-B", "-c", code], env=self.env(PATH="/nonexistent"), check=True,
                           timeout=60)
        self.assertFalse(spool.exists())
        self.assertEqual((self.state_home / "mux-job/rex/wait.log").read_text().count("codex queue --thread thread-1 "
                                                                                      "failed"), 2)

    def test_a_detaching_wait_remembers_the_rex_terminal_and_its_anchor_before_it_forks(self) -> None:
        # The wiring of Backend.before_detach in mux-job wait (the detach itself is stubbed),
        # and no REX_BLOCK, or Herdr nested in the Rex block, remembers no terminal.
        self.run_job("quick", "true")
        code = (f"import json, os, sys; sys.path.insert(0, {str(LIB)!r}); import mux_shared; "
                "from mux_job import core; from mux_rex import job; "
                "mux_shared.process_table = lambda: {os.getpid(): (77, '??', 'Mon Dec  7 10:00:01 2026'), "
                "77: (76, 'ttys042', 'Mon Dec  7 10:00:00 2026'), 76: (1, 'ttys042', 'Mon Dec  7 09:00:00 2026'), "
                "1: (0, '??', 'Mon Dec  7 08:00:00 2026')}; "
                "core.detach = lambda: print(json.dumps([os.environ.get('MUX_NOTICE_TTY'), "
                "os.environ.get('MUX_NOTICE_TTY_ANCHOR')])) or False; "
                "sys.exit(job.main(['wait', 'quick', '--thread', 'thread-1', '--timeout-min', '1']))")
        for extra, expected in (({}, ["/dev/ttys042", "76 Mon Dec  7 09:00:00 2026"]),
                                ({"REX_BLOCK": ""}, ["none", None]),
                                ({"HERDR_ENV": "1"}, ["none", None])):
            done = subprocess.run([sys.executable, "-B", "-c", code], env=self.env(MUX_NOTICE_TTY="", **extra),
                                  capture_output=True, text=True, timeout=60, check=False)
            self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
            self.assertEqual(json.loads(done.stdout.splitlines()[0]), expected, extra)
            self.assertIn("armed: mux-job wait quick wakes Codex thread thread-1", done.stdout)

    def test_a_missing_program_fails_with_127(self) -> None:
        self.run_job("ghost", "no-such-program-xyz")
        self.assertIn("RESULT: BLOCKED exit 127", self.wait("ghost").stdout)
        self.assertIn("cannot run no-such-program-xyz", self.files("ghost", ".log").read_text())

    def test_names_and_usage(self) -> None:
        self.assertEqual(self.cli("run", "Bad_Name", "--", "true").returncode, 2)
        self.assertEqual(self.cli("run", "ok").returncode, 2)
        self.assertEqual(self.cli("status", "nope").returncode, 1)
        self.assertEqual(self.cli("log", "nope").returncode, 1)
        outside = self.cli("run", "x", "--", "true", REX_BLOCK="")
        self.assertEqual(outside.returncode, 1)
        self.assertIn("pass --workspace SESSION", outside.stderr)

    def test_cross_session_block_open_close_block_and_capture(self) -> None:
        other = "session:02-other"
        self.run_job("cross", "sh", "-c", "echo hello-cross-job", extra=("--workspace", other, "--keep-open"),
                     REX_SESSION=SESSION)
        self.wait("cross", REX_SESSION=SESSION)
        record = self.record("cross")
        block = record["block_id"]
        self.assertEqual(record["session_id"], other)
        self.wait_for(lambda: "fake shell idle" in self.output(block), what="the login shell")
        # From caller in SESSION (both REX_BLOCK and REX_SESSION set to SESSION, strict scoping ON):
        rows = json.loads(self.cli("status", "cross", "--json", REX_SESSION=SESSION).stdout)["jobs"]
        self.assertIs(rows[0]["window_open"], True)
        probe = (f"import json, sys; sys.path.insert(0, {str(LIB)!r}); from mux_rex import job; "
                 f"before = job.block_open({block!r}); "
                 f"captured = job.rex('capture', '-b', {block!r}, '--trim', '--unwrap'); "
                 f"ws = job.Rex().default_workspace(); "
                 f"job.close_block({block!r}); "
                 f"after = job.block_open({block!r}); "
                 f"print(json.dumps({{'before': before, 'captured': captured, 'ws': ws, 'after': after}}))")
        done = subprocess.run([sys.executable, "-B", "-c", probe], env=self.env(REX_SESSION=SESSION),
                              capture_output=True, text=True, check=True, timeout=30)
        info = json.loads(done.stdout)
        self.assertIs(info["before"], True)
        self.assertIn("hello-cross-job", info["captured"])
        self.assertEqual(info["ws"], SESSION)  # whoami kept REX_BLOCK/REX_SESSION
        self.assertIs(info["after"], False)
        self.assertNotIn(block, self.load()["blocks"])
        # Stopping a running job in another session from SESSION also closes its block cleanly.
        self.run_job("crossrun", "sleep", "600", extra=("--workspace", other), REX_SESSION=SESSION)
        block2 = self.record("crossrun")["block_id"]
        self.wait_for(lambda: self.record("crossrun").get("job_pgid"), what="the cross-session job pgid")
        stopped = self.cli("stop", "crossrun", REX_SESSION=SESSION)
        self.assertEqual(stopped.returncode, 0, stopped.stdout + stopped.stderr)
        self.assertNotIn(block2, self.load()["blocks"])

    # ownership ------------------------------------------------------------------------

    def test_the_owner_is_recorded_and_shown_tagged(self) -> None:
        lane = self.open_lane("lane-a")
        self.run_job("inlane", "true", LOOMATIC_LANE="lane-a", LOOMATIC_LANE_GENERATION="g1")
        self.run_job("mine", "true")
        self.run_job("orphan", "true", REX_BLOCK="block:99-gone")
        for name in ("inlane", "mine", "orphan"):  # wait ends at the first of its jobs
            self.wait(name)
        record = self.record("inlane")
        self.assertEqual((record["owner_lane"], record["owner_generation"], record["owner_pane"]),
                         ("lane-a", "g1", CALLER))
        mine = self.record("mine")
        self.assertEqual((mine["owner_pane"], "owner_lane" in mine, "owner_generation" in mine), (CALLER, False, False))
        # A generation without a lane is not recorded.
        self.run_job("stray-gen", "true", LOOMATIC_LANE_GENERATION="g9")
        self.assertNotIn("owner_generation", self.record("stray-gen"))
        self.wait("stray-gen")
        # An old record has no owner fields: shown as -.
        self.fabricate("old", "done", 60)

        def owners() -> dict[str, str]:
            rows = self.cli("status").stdout.splitlines()
            return {row.split("\t")[0]: row.split("\t")[4] for row in rows}

        self.assertEqual(owners(), {"inlane": "owner lane-a", "mine": "owner block:00-caller",
                                    "old": "owner -", "orphan": "owner block:99-gone (pane gone)",
                                    "stray-gen": "owner block:00-caller"})
        rows = {row["name"]: row for row in json.loads(self.cli("status", "--json").stdout)["jobs"]}
        self.assertEqual({key: rows["inlane"][key] for key in ("owner", "owner_state", "owner_lane", "owner_generation",
                                                                 "owner_pane")},
                         {"owner": "lane-a", "owner_state": "live", "owner_lane": "lane-a", "owner_generation": "g1",
                          "owner_pane": CALLER})
        self.assertEqual((rows["old"]["owner"], rows["old"]["owner_state"], rows["old"]["owner_lane"]),
                         ("-", None, None))
        self.assertEqual(rows["orphan"]["owner_state"], "pane gone")
        # One check per owner pane, however many jobs it owns.
        before = len(self.calls("block", "inspect", CALLER))
        self.cli("status")
        self.assertEqual(len(self.calls("block", "inspect", CALLER)) - before, 1)
        # The lane released here (its mirror gone): closed. A local start record keeps it open just as well.
        lane.unlink()
        self.assertEqual(owners()["inlane"], "owner lane-a (closed)")
        self.open_lane("lane-a", generation="g2", suffix=".lane")  # resumed: a new generation, still that lane
        self.assertEqual(owners()["inlane"], "owner lane-a")

    def test_a_bare_clean_inside_a_lane_touches_only_its_own_jobs(self) -> None:
        self.open_lane("lane-a")
        self.open_lane("lane-b")
        self.run_job("job-a", "sh", "-c", "exit 2", LOOMATIC_LANE="lane-a", MUX_JOB_AUTO_PRUNE="0")
        self.run_job("job-b", "sh", "-c", "exit 2", LOOMATIC_LANE="lane-b", MUX_JOB_AUTO_PRUNE="0")
        self.run_job("job-c", "true", MUX_JOB_AUTO_PRUNE="0")
        for name in ("job-a", "job-b", "job-c"):  # wait ends at the first of its jobs
            self.wait(name)
        self.fabricate("job-old", "failed", 60)
        in_lane = self.cli("clean", LOOMATIC_LANE="lane-a", MUX_JOB_AUTO_PRUNE="0")
        self.assertEqual(in_lane.returncode, 0, in_lane.stderr)
        self.assertEqual(in_lane.stdout.splitlines(), [
            "job-a: failed; no window; removed job-a.log, job-a.result, job-a.json",
            "left 3 jobs of other owners alone (inside lane lane-a a bare clean touches only its own; mux-job status "
            "lists them)"])
        self.assertEqual(self.names(), ["job-b", "job-c", "job-old"])
        # Another lane with no job of its own: nothing removed. A named clean is explicit and goes anywhere.
        self.assertEqual(self.cli("clean", LOOMATIC_LANE="lane-z", MUX_JOB_AUTO_PRUNE="0").stdout.splitlines()[-1][:21],
                         "left 3 jobs of other ")
        self.assertEqual(self.names(), ["job-b", "job-c", "job-old"])
        named = self.cli("clean", "job-old", LOOMATIC_LANE="lane-a", MUX_JOB_AUTO_PRUNE="0")
        self.assertEqual(named.stdout, "job-old: failed; no window; removed job-old.log, job-old.json\n")
        # The coordinator (no lane) keeps today's bare clean: every finished job.
        everything = self.cli("clean", MUX_JOB_AUTO_PRUNE="0")
        self.assertEqual([line.split(":")[0] for line in everything.stdout.splitlines()], ["job-b", "job-c"])
        self.assertEqual(self.names(), [])

    def test_run_refuses_to_replace_another_live_lanes_job_and_allows_its_owner(self) -> None:
        lane_b = self.open_lane("lane-b")
        self.run_job("shared", "sh", "-c", "echo evidence; exit 4", LOOMATIC_LANE="lane-b",
                     LOOMATIC_LANE_GENERATION="g1")
        self.wait("shared")
        self.fabricate("shared-2", "done", 60)  # taken: the suggestion skips it
        for env in ({"LOOMATIC_LANE": "lane-a"}, {}):  # another lane, and the coordinator
            with self.subTest(env=env):
                refused = self.cli("run", "shared", "--cwd", str(self.cwd), "--", "true", **env)
                self.assertEqual(refused.returncode, 1, refused.stdout)
                self.assertIn("mux-job run: shared is a finished job (failed) of lane lane-b, which is still open: its "
                              "log and result are that lane's evidence, so this run does not replace them. Use a "
                              "different name, for example shared-3", refused.stderr)
                self.assertIn("evidence", self.files("shared", ".log").read_text())
                self.assertEqual(self.record("shared")["owner_lane"], "lane-b")
        self.assertEqual(len(self.calls("window", "new")), 1)
        # Its owner re-runs it, also after a resume (a new generation).
        again = self.run_job("shared", "true", LOOMATIC_LANE="lane-b", LOOMATIC_LANE_GENERATION="g2")
        self.assertIn("started job shared", again.stdout)
        self.wait("shared")
        self.assertEqual(self.record("shared")["owner_generation"], "g2")
        # Once lane-b is no longer open here its jobs are anyone's to replace.
        lane_b.unlink()
        self.run_job("shared", "true", LOOMATIC_LANE="lane-a")
        self.wait("shared")
        # The coordinator re-runs a name it owns; a lane may replace the coordinator's finished job (no owner lane).
        self.run_job("coord", "true")
        self.wait("coord")
        self.run_job("coord", "true")
        self.wait("coord")
        self.run_job("coord", "true", LOOMATIC_LANE="lane-a")
        self.wait("coord")
        # An old record without owner fields is never guarded.
        self.fabricate("legacy", "failed", 60)
        self.run_job("legacy", "true", LOOMATIC_LANE="lane-a")

    def test_a_former_lane_variable_owns_nothing(self) -> None:
        """After the rename the owner lane is LOOMATIC_LANE; a job started with only a former DOTFILES_LANE (a lane
        started before the rename) is the unnamed lane's, which owns no live lane's jobs, and a former name beside
        LOOMATIC_LANE changes nothing. Mutation caught: reading the owner from the former variable again (it could
        then replace or clean another live lane's evidence)."""
        self.open_lane("lane-a")
        self.open_lane("lane-b")
        self.run_job("beside", "true", LOOMATIC_LANE="lane-a", DOTFILES_LANE="lane-b", LOOMATIC_LANE_GENERATION="g1")
        self.run_job("former", "true", DOTFILES_LANE="lane-b", DOTFILES_LANE_GENERATION="g1")
        self.run_job("job-b", "sh", "-c", "echo evidence; exit 4", LOOMATIC_LANE="lane-b", MUX_JOB_AUTO_PRUNE="0")
        for name in ("beside", "former", "job-b"):  # wait ends at the first of its jobs
            self.wait(name)
        self.assertEqual((self.record("beside")["owner_lane"], self.record("beside")["owner_generation"]),
                         ("lane-a", "g1"))
        self.assertEqual(self.record("former")["owner_lane"], "(unnamed)")
        self.assertNotIn("owner_generation", self.record("former"))
        for names in ({"DOTFILES_LANE": "lane-b"}, {"LOOMATIC_LANE": "lane-a", "DOTFILES_LANE": "lane-b"}):
            with self.subTest(names=names):
                refused = self.cli("run", "job-b", "--cwd", str(self.cwd), "--", "true", **names)
                self.assertEqual(refused.returncode, 1, refused.stdout)
                self.assertIn("of lane lane-b, which is still open", refused.stderr)
                cleaned = self.cli("clean", MUX_JOB_AUTO_PRUNE="0", **names)
                self.assertNotIn("job-b:", cleaned.stdout)
                self.assertIn("job-b", self.names())
        # Its owner re-runs it.
        self.run_job("job-b", "true", LOOMATIC_LANE="lane-b")
        self.wait("job-b")

    # expiry ---------------------------------------------------------------------------

    def test_prune_by_age_with_the_never_cases(self) -> None:
        day = 24 * HOUR
        self.fabricate("done-old", "done", 25 * HOUR)
        self.fabricate("done-new", "done", 23 * HOUR)
        self.fabricate("failed-old", "failed", 8 * day)
        self.fabricate("failed-new", "failed", 6 * day)
        self.fabricate("stopped-old", "stopped", 8 * day, exit_code=143)
        dead = subprocess.Popen(["true"])
        dead.wait()
        # A runner that died without recording an end (gone), started long ago.
        self.fabricate("gone-old", "running", 8 * day, runner_pid=dead.pid, ended_at=None)
        self.fabricate("running-old", "running", 30 * day, runner_pid=os.getpid(), ended_at=None)
        self.open_block("block:kept")
        self.fabricate("keep-old", "done", 30 * day, keep_open=True, block_id="block:kept")
        self.open_block("block:left")
        self.fabricate("left-open", "failed", 8 * day, block_id="block:left")
        listing = self.cli("prune", "--dry-run")
        self.assertEqual(listing.returncode, 0, listing.stderr)
        lines = listing.stdout.splitlines()
        self.assertEqual([line.split(":")[0] for line in lines],
                         ["done-old", "failed-old", "gone-old", "left-open", "stopped-old"])
        self.assertRegex(lines[0], r"^done-old: done, ended 1\.0 d ago \(expired\); would remove$")
        self.assertTrue(lines[3].endswith("(expired); would remove and close its window"), lines[3])
        self.assertEqual(len(self.names()), 9)
        self.assertEqual(self.calls("block", "close"), [])
        done = self.cli("prune")
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("done-old: done, ended 1.0 d ago (expired); removed done-old.log, done-old.json", done.stdout)
        self.assertEqual(self.names(), ["done-new", "failed-new", "keep-old", "running-old"])
        self.assertIn("block:kept", self.load()["blocks"])
        self.assertEqual([row[2] for row in self.calls("block", "close")], ["block:left"])
        self.assertTrue(self.cli("prune").stdout.startswith("nothing to prune (done jobs go after 24 h, failed, "
                                                            "stopped or gone ones after 7 days, the oldest finished "
                                                            "past 100 jobs or 1024 MiB)"))
        # A window it cannot check is never pruned (rex fails).
        self.fabricate("unsure", "done", 30 * day, block_id="block:unsure")
        broken = self.cli("prune", MUX_JOB_REX="/nonexistent/rex")
        self.assertIn("unsure", self.names(), broken.stdout + broken.stderr)

    def test_prune_caps_count_and_size_done_first(self) -> None:
        self.fabricate("failed-oldest", "failed", 5 * HOUR, log_bytes=100)
        self.fabricate("failed-old", "failed", 4 * HOUR, log_bytes=100)
        self.fabricate("done-old", "done", 3 * HOUR, log_bytes=100)
        self.fabricate("done-new", "done", 2 * HOUR, log_bytes=100)
        self.fabricate("running", "running", 9 * HOUR, runner_pid=os.getpid(), ended_at=None, log_bytes=100)
        capped = self.cli("prune", "--dry-run", MUX_JOB_PRUNE_MAX_JOBS="3")
        self.assertEqual([line.split(":")[0] for line in capped.stdout.splitlines()], ["done-old", "done-new"])
        self.assertIn("(over the cap); would remove", capped.stdout)
        self.assertEqual([line.split(":")[0] for line in
                          self.cli("prune", "--dry-run", MUX_JOB_PRUNE_MAX_JOBS="2").stdout.splitlines()],
                         ["done-old", "done-new", "failed-oldest"])
        # By size: one byte allows nothing finished to stay; the running job stays whatever the cap.
        sized = self.cli("prune", MUX_JOB_PRUNE_MAX_BYTES="1")
        self.assertEqual([line.split(":")[0] for line in sized.stdout.splitlines()],
                         ["done-old", "done-new", "failed-oldest", "failed-old"])
        self.assertEqual(self.names(), ["running"])

    def test_the_automatic_prune_is_throttled_and_can_be_turned_off(self) -> None:
        stamp = self.state_home / "mux-job/rex/.pruned"
        self.fabricate("expired", "done", 48 * HOUR)
        # Never on status, log or wait.
        self.cli("status")
        self.cli("log", "expired")
        self.assertEqual(self.names(), ["expired"])
        self.assertFalse(stamp.exists())
        # MUX_JOB_AUTO_PRUNE=0: run and clean leave it.
        self.run_job("first", "true", MUX_JOB_AUTO_PRUNE="0")
        self.wait("first")
        self.cli("clean", "first", MUX_JOB_AUTO_PRUNE="0")
        self.assertEqual(self.names(), ["expired"])
        self.assertFalse(stamp.exists())
        # The first run prunes and stamps; it says so on stderr.
        started = self.run_job("second", "true")
        self.assertIn("mux-job: pruned 1 expired job (expired; mux-job prune --dry-run shows what is next)",
                      started.stderr)
        self.assertEqual(self.names(), ["second"])
        self.assertTrue(stamp.exists())
        self.wait("second")
        # Within the hour clean does not prune again.
        self.fabricate("expired", "done", 48 * HOUR)
        cleaned = self.cli("clean", "second")
        self.assertEqual(cleaned.stderr, "")
        self.assertEqual(self.names(), ["expired"])
        # An hour later it does.
        old = time.time() - 2 * HOUR
        os.utime(stamp, (old, old))
        cleaned = self.cli("clean")
        self.assertIn("mux-job: pruned 1 expired job", cleaned.stderr)
        self.assertEqual(self.names(), [])
        self.assertGreater(stamp.stat().st_mtime, time.time() - 60)

    # the launcher ----------------------------------------------------------------------------

    def test_lane_allowed_and_herdr_runs_herdr_job(self) -> None:
        in_lane = self.cli("run", "lint", "--", "true", program=LAUNCHER, LOOMATIC_LANE="lane-x",
                           LOOMATIC_LANE_ALLOW="", MUX_BACKEND="rex")
        self.assertEqual(in_lane.returncode, 0, in_lane.stderr)
        self.assertIn("RESULT: done", self.cli("wait", "lint", "--foreground", program=LAUNCHER,
                                               LOOMATIC_LANE="lane-x", MUX_BACKEND="rex").stdout)
        # On the Herdr backend mux-job runs herdr-job (test_mux_herdr_job.py): not installed here.
        herdr = self.cli("status", program=LAUNCHER, MUX_BACKEND="herdr")
        self.assertEqual(herdr.returncode, 127)
        self.assertIn("mux-job: herdr-job not found: sync the herdr component", herdr.stderr)
        self.assertEqual(self.calls("whoami"), [["whoami", "--json"]])

    def test_fable_b4_lane_job_runs_with_lane_exec_guard_in_fresh_shell(self) -> None:
        """fable-b #4 (Rex): a job started from a lane must run with the lane's exec-time guard and lane markers
        even when the job's Rex window starts as a fresh shell without caller lane variables."""
        with self.edit_state() as state:
            state["fresh_shell"] = True
        shims = str(LIB / "mux_lane/shims")
        probe = ("import json, os, sys; "
                 "open(sys.argv[1], 'w').write(json.dumps({"
                 "'path0': (os.environ.get('PATH') or '').split(os.pathsep)[0], "
                 "'lane': os.environ.get('LOOMATIC_LANE'), "
                 "'allow': os.environ.get('LOOMATIC_LANE_ALLOW'), "
                 "'shims': os.environ.get('LOOMATIC_LANE_SHIMS'), "
                 "'keys': [v for k, v in sorted(os.environ.items()) if k.startswith('GIT_CONFIG_KEY_')]"
                 "}))")
        lane_out = self.tmp / "lane-env.json"
        self.run_job("guarded", sys.executable, "-c", probe, str(lane_out),
                     LOOMATIC_LANE="lane-a", LOOMATIC_LANE_ALLOW="merge")
        self.wait("guarded")
        seen = json.loads(lane_out.read_text())
        self.assertEqual(seen["path0"], shims, seen)
        self.assertEqual(seen["lane"], "lane-a", seen)
        self.assertEqual(seen["allow"], "", seen)
        self.assertEqual(seen["shims"], shims, seen)
        self.assertIn("hook.loomatic-lane-guard.event", seen["keys"], seen)

        # A coordinator's job stays unguarded.
        coord_out = self.tmp / "coord-env.json"
        self.run_job("coord", sys.executable, "-c", probe, str(coord_out))
        self.wait("coord")
        coord_seen = json.loads(coord_out.read_text())
        self.assertIsNone(coord_seen["lane"], coord_seen)
        self.assertNotEqual(coord_seen["path0"], shims, coord_seen)

    def test_fable_b4_lane_job_fails_closed_when_guard_setup_fails(self) -> None:
        """fable-b #4: when setting up the lane guard raises RuntimeError, the job runner must fail closed:
        never run the job's command and never exec an unguarded --keep-open shell."""
        import mux_shared

        sentinel = self.tmp / "should-not-run"
        name, token = "broken-guard", "tok-broken"
        backend = job.Rex()
        with mock.patch.dict(os.environ, {"XDG_STATE_HOME": str(self.state_home)}):
            backend.store.write_record(name, {
                "name": name, "token": token, "backend": "rex", "state": "starting",
                "cwd": str(self.tmp), "command": [sys.executable, "-c", f"open({str(sentinel)!r}, 'w').close()"],
                "owner_lane": "lane-a", "keep_open": True,
            })
            runner = job_core.Runner(backend, name, token,
                                     [sys.executable, "-c", f"open({str(sentinel)!r}, 'w').close()"])
            with mock.patch.object(mux_shared, "service_guard_env",
                                   side_effect=RuntimeError("missing lane shims")), \
                 mock.patch.object(backend, "report"), \
                 mock.patch.object(backend, "close_own"), \
                 mock.patch.object(job_core.os, "execv",
                                   side_effect=AssertionError("os.execv must not open an unguarded shell")), \
                 mock.patch.object(job_core.os, "execve",
                                   side_effect=AssertionError("os.execve must not open an unguarded shell")):
                code = runner.run()
        self.assertNotEqual(code, 0)
        self.assertFalse(sentinel.exists(), "job command ran despite guard setup failure")


def children(pid: int) -> list[int]:
    rows = subprocess.run(["ps", "-A", "-o", "pid=", "-o", "ppid="], capture_output=True, text=True).stdout
    return [int(child) for child, parent in (row.split() for row in rows.splitlines() if row.strip())
            if int(parent) == pid]


def stubborn_group() -> int:
    """A process ignoring SIGTERM and SIGHUP in its own process group (pgid == pid), orphaned so launchd or init
    reaps it once killed: its PID."""
    ignorer = (f"{shlex.quote(sys.executable)} -c 'import signal, time; "
               "signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.signal(signal.SIGHUP, signal.SIG_IGN); "
               "time.sleep(600)'")
    out = subprocess.run([sys.executable, "-c", "import subprocess, sys; "
                          "p = subprocess.Popen(sys.argv[1], shell=True, start_new_session=True, "
                          "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL); "
                          "print(p.pid)", f"exec {ignorer}"], capture_output=True, text=True, check=True, timeout=30)
    time.sleep(0.5)  # its handlers are set
    hygiene.register_group(int(out.stdout.strip()))
    return int(out.stdout.strip())


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    try:  # a zombie is gone too
        state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    except OSError:
        return True
    return bool(state) and not state.startswith("Z")



def group_alive(pgid: int) -> bool:
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True

def setUpModule() -> None:
    hygiene.install()


def tearDownModule() -> None:
    hygiene.finish()


if __name__ == "__main__":
    unittest.main()
