"""mux-job's generic logic, against the in-memory fake provider (tests/fakes/fake_provider.py), run once for every
provider.

In process: the job's pane opened labeled job-<name> with only the runner (its command stays in the record), a stray
labeled pane refused with the provider's read hint (in any workspace), a running job refused and a finished one's pane
closed, a failed open dropping the record, the runner's sidebar status and its own close, the end notification by
capability (program-status: only with --notify; without it always), a moved pane followed and recorded, a stop before
the runner started, a pane gone, an owner pane gone, and a failed Codex wake told through notify after the wait kept
what its notices need (prepare_notify). The runner's terminal, log and summary need no provider.

End to end (the scenarios test_mux_rex_job and test_mux_herdr_job ran once per provider): the CLI in process over the
running fake (tests/fakes/fake_running_provider.py), whose panes run the runner (tests/fakes/fake_job_runner.py) in
their own session: run and wait, the result and the log, auto-close and --keep-open, stop and its process-group rules,
a hangup, Ctrl-C, ownership and the lane rules, prune. The Rex and Herdr providers' own forms (a window or a tab, OSC
7501 or display metadata, a moved Herdr pane found by its label and shell) are the contract suite's
(test_mux_provider_contract.py).
"""
from __future__ import annotations

import argparse
import contextlib
import fcntl
import io
import json
import os
import re
import select
import shlex
import signal
import stat
import struct
import subprocess
import sys
import threading
import time
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest

from fake_provider import FakeProvider
from fake_running_provider import RUNNER, RunningProvider
from mux_job import core
from mux_shared import Capability


@pytest.fixture
def home(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    monkeypatch.setenv("XDG_STATE_HOME", str(tmp_path / "state"))
    for name in list(os.environ):
        if name.startswith(("LOOMATIC_LANE", "DOTFILES_LANE", "MUX_JOB_", "CODEX_", "CLAUDE_CODE_")):
            monkeypatch.delenv(name)
    monkeypatch.setenv("MUX_JOB_CLOSE_DELAY_S", "0")
    monkeypatch.setenv("MUX_JOB_AUTO_PRUNE", "0")
    monkeypatch.setenv("MUX_JOB_STOP_RECORD_S", "0.2")
    (tmp_path / "project").mkdir()
    return tmp_path


@pytest.fixture
def signals() -> Iterator[None]:
    """The runner installs its own handlers: put the test process's back."""
    saved = {signum: signal.getsignal(signum) for signum in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT)}
    yield
    for signum, handler in saved.items():
        signal.signal(signum, handler)


def provider(*capabilities: Capability) -> FakeProvider:
    fake = FakeProvider(frozenset(capabilities), error=core.job_error)
    fake.own = fake.add_pane("caller")
    return fake


def run_job(jobs: core.JobCore, home: Path, name: str, *command: str, keep_open: bool = False, notify: bool = False,
            workspace: str | None = None) -> int:
    args = argparse.Namespace(name=name, cwd=str(home / "project"), command=list(command), keep_open=keep_open,
                              notify=notify, workspace=workspace)
    return jobs.run(args)


def run_runner(jobs: core.JobCore, fake: FakeProvider, name: str) -> int:
    """The runner, as the job's pane runs it: this process is that pane (own pane), its command from the record."""
    data = jobs.store.read_record(name) or {}
    fake.own = str(data["pane_id"])
    return core.Runner(jobs, name, str(data["token"]), []).run()


def test_run_opens_a_labeled_pane_with_only_the_runner_and_records_its_ids(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake, "doc\n\nmore", Path("/runner.py"))
    assert run_job(jobs, home, "build", "sh", "-c", "echo secret=hunter2") == 0
    pane = next(pane for pane in fake.table.values() if pane.label == "job-build")
    token = jobs.store.read_record("build")["token"]
    assert pane.argv[-5:] == ["/runner.py", "runner", "build", "--token", token]  # no `--`, no command
    assert pane.env["FAKE_CLI"] == "/fake/cli" and pane.env["XDG_STATE_HOME"] == str(home / "state")
    record = jobs.store.read_record("build")
    assert (record["backend"], record["pane_id"], record["workspace_id"]) == ("fake", pane.pane_id, "ws1")
    assert record["command"] == ["sh", "-c", "echo secret=hunter2"]
    assert "owner_pane" not in record  # FAKE_PANE_ID is unset here
    assert f"started job build: sh in pane job-build ({pane.pane_id}, workspace ws1)" in capsys.readouterr().out


def test_a_workspace_is_resolved_by_the_provider_and_outside_a_pane_one_is_needed(home: Path) -> None:
    fake = provider()
    fake.workspaces_by_id["ws2"] = "other"
    jobs = core.JobCore(fake)
    run_job(jobs, home, "lint", "true", workspace="other")
    assert jobs.store.read_record("lint")["workspace_id"] == "ws2"
    fake.own = None
    with pytest.raises(core.JobError, match="pass --workspace"):
        run_job(jobs, home, "docs", "true")


def test_a_stray_labeled_pane_is_refused_with_the_providers_read_hint(home: Path) -> None:
    fake = provider()
    stray = fake.add_pane("job-api")
    jobs = core.JobCore(fake)
    with pytest.raises(core.JobError) as refused:
        run_job(jobs, home, "api", "true")
    assert str(refused.value) == (f"pane {stray} is labeled job-api but mux-job has no record of it (left over or "
                                  f"started by hand); read it (fake read {stray}) and close it yourself, then run "
                                  "again")
    assert jobs.store.read_record("api") is None
    assert not [call for call in fake.calls if call[0] == "open_pane"]  # nothing opened


def test_a_stray_labeled_pane_in_another_workspace_is_refused_too(home: Path) -> None:
    # The job records are this machine's, whatever workspace a job opened in: the stray check lists every one.
    fake = provider()
    fake.workspaces_by_id["ws2"] = "other"
    stray = fake.add_pane("job-api", "ws2")
    jobs = core.JobCore(fake)
    with pytest.raises(core.JobError, match=f"pane {stray} is labeled job-api but mux-job has no record of it"):
        run_job(jobs, home, "api", "true")
    assert ("list_panes", None) in fake.calls
    assert jobs.store.read_record("api") is None


def test_a_running_job_is_refused_and_a_finished_one_closes_its_previous_pane(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "api", "sleep", "9")
    first = jobs.store.read_record("api")["pane_id"]
    jobs.store.update("api", jobs.store.read_record("api")["token"], runner_pid=os.getpid(),
                      runner_started=core.pid_started(os.getpid()), state="running")
    with pytest.raises(core.JobError, match=r"api is still running \(pane job-api"):
        run_job(jobs, home, "api", "true")
    jobs.store.update("api", jobs.store.read_record("api")["token"], state="done", exit_code=0, runner_pid=None)
    capsys.readouterr()
    run_job(jobs, home, "api", "true")
    assert first not in fake.table
    assert ("close_pane", first) in fake.calls
    assert "(closed the pane of its previous run, done)" in capsys.readouterr().out


@pytest.mark.parametrize(("capabilities", "notify", "notified"), [
    ((), False, True), ((), True, True),
    ((Capability.PROGRAM_STATUS,), False, False), ((Capability.PROGRAM_STATUS,), True, True)])
def test_the_end_notifies_with_notify_or_always_without_program_status(
        home: Path, signals: None, capabilities: tuple[Capability, ...], notify: bool, notified: bool) -> None:
    fake = provider(*capabilities)
    jobs = core.JobCore(fake)
    run_job(jobs, home, "build", "sh", "-c", "echo ok", notify=notify)
    pane = jobs.store.read_record("build")["pane_id"]
    assert run_runner(jobs, fake, "build") == 0
    assert [row["state"] for row in fake.sidebar] == ["working", "done"]
    assert {row["source"] for row in fake.sidebar} == {"loomatic:mux-job"}
    assert fake.sidebar[-1]["text"].startswith("build: sh finished at")
    assert fake.sidebar[-1]["title"].startswith("job-build: sh finished at")
    if notified:
        assert len(fake.notices) == 1, fake.notices
        [(title, body, sound, here, whole)] = fake.notices
        assert (title, sound, here, whole) == ("Job build done", "done", True, False)  # a job's may be shortened
        assert body.startswith("build: sh finished at")
    else:
        assert fake.notices == []
    assert pane not in fake.table  # it closed its own pane
    assert jobs.store.read_record("build")["state"] == "done"
    assert (home / "state/mux-job/fake/build.result").read_text().endswith("RESULT: done\n")


def test_a_failure_reports_the_error_with_the_log_hint_only_in_the_notification(home: Path, signals: None) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "tests", "sh", "-c", "exit 3")
    assert run_runner(jobs, fake, "tests") == 3
    error = fake.sidebar[-1]
    assert error["state"] == "error"
    assert error["text"].endswith(". Log: mux-job log tests")
    assert error["title"].startswith("job-tests: sh failed at") and "Log:" not in error["title"]
    [(title, body, sound, _, _)] = fake.notices
    assert (title, sound) == ("Job tests failed", "request")
    assert "exit 3" in body and body.endswith("Log: mux-job log tests")
    assert "RESULT: BLOCKED exit 3" in (home / "state/mux-job/fake/tests.result").read_text()


def test_a_moved_pane_is_followed_recorded_and_closed_where_it_is(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "roam", "sleep", "9", keep_open=True)
    token = jobs.store.read_record("roam")["token"]
    jobs.store.update("roam", token, state="done", exit_code=0)
    moved = fake.move(jobs.store.read_record("roam")["pane_id"])
    capsys.readouterr()
    assert jobs.status(["roam"], as_json=True) == 0
    assert json.loads(capsys.readouterr().out)["jobs"][0]["window_open"] is True
    assert jobs.store.read_record("roam")["pane_id"] == moved  # recorded where it is now
    assert jobs.clean(["roam"], keep_files=False) == 0
    assert moved not in fake.table
    assert ("close_pane", moved) in fake.calls


def test_a_stop_before_the_runner_started_records_it_and_closes_the_pane(home: Path, capsys) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "early", "sleep", "9")
    pane = jobs.store.read_record("early")["pane_id"]
    capsys.readouterr()
    assert jobs.stop(["early"]) == 0
    assert pane not in fake.table
    record = jobs.store.read_record("early")
    assert (record["state"], record["exit_code"]) == ("stopped", 143)
    assert "early: stopped (exit 143); pane closed" in capsys.readouterr().out


def test_a_pane_closed_before_its_runner_wrote_is_gone(home: Path) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "lost", "true")
    fake.vanish(jobs.store.read_record("lost")["pane_id"])
    text = jobs.wait_for(["lost"], 0.05)
    assert "its pane closed or its runner died before it finished" in text
    assert text.endswith("RESULT: BLOCKED gone")


def test_an_owner_pane_that_is_gone_is_tagged(home: Path, capsys, monkeypatch: pytest.MonkeyPatch) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    monkeypatch.setenv("FAKE_PANE_ID", str(fake.own))
    run_job(jobs, home, "own", "true")
    token = jobs.store.read_record("own")["token"]
    jobs.store.update("own", token, state="done", exit_code=0)
    fake.vanish(str(fake.own))
    capsys.readouterr()
    jobs.status(["own"], as_json=False)
    assert f"owner {fake.own} (pane gone)" in capsys.readouterr().out


def test_a_detaching_wait_prepares_its_notices_and_a_failed_wake_notifies(
        home: Path, capsys, monkeypatch: pytest.MonkeyPatch) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    run_job(jobs, home, "quick", "true")
    monkeypatch.setattr(core, "detach", lambda: False)
    parser = jobs.parser()
    args = parser.parse_args(["wait", "quick", "--thread", "thread-1"])
    assert jobs.wait(args, parser) == 0
    assert fake.prepared == 1
    assert "armed: mux-job wait quick wakes Codex thread thread-1" in capsys.readouterr().out
    monkeypatch.setenv("PATH", str(home / "empty"))
    jobs.wake_codex("thread-1", "outcome line")
    assert fake.notices == [("mux-job wait could not wake Codex thread thread-1", "outcome line", "request", False,
                            False)]


# The runner, its log and its terminal (no provider) ---------------------------------------------------------------

def test_titles_carry_the_program_and_one_allowlisted_subcommand() -> None:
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
        ("env", "A=1", "pnpm", "test", "--", "--token=x"): "pnpm test",
    }
    for command, expected in cases.items():
        assert core.summarize(list(command)) == expected, command
    assert not hasattr(core, "B"), "no module-global backend: JobCore(provider) holds it"


def log_text(chunks: list[bytes], partial_s: float = 1.0) -> bytes:
    text = core.LogText(partial_s)
    out = b"".join(text.feed(chunk, now=0.0) for chunk in chunks)
    return out + text.close()


@pytest.mark.parametrize(("chunks", "expected"), [
    ([b"\x1b[1;32mgreen\x1b[0m done\r\n"], b"green done\n"),
    ([b"a\x1b", b"[3", b"1mb\x1b[0", b"m\n"], b"ab\n"),
    ([b"\x1b]0;ti", b"tle\x07x\x1b]2;t\x1b", b"\\y\n"], b"xy\n"),
    ([b"one\r", b"\ntwo\r\r\n"], b"one\ntwo\n"),
    ([b"10%\r50%", b"\r100%\x1b[K\r\n"], b"100%\n"),
    ([b"a\tb\x07\x08c\x00\n"], b"a\tbc\n"),
    ([b"x\ntail"], b"x\ntail"),
    ([b"x\n\x1b[3"], b"x\n"),
], ids=["colors and CRLF", "an escape cut between chunks", "a title (OSC, BEL or ST)", "CR and LF in two chunks",
        "a progress bar keeps its last state", "other control characters go, tabs stay", "an unfinished line at the end",
        "an unfinished escape at the end"])
def test_the_log_escapes_line_ends_and_carriage_returns(chunks: list[bytes], expected: bytes) -> None:
    assert log_text(chunks) == expected


def test_an_unfinished_line_reaches_the_log_after_partial_s() -> None:
    text = core.LogText(1.0)
    assert text.feed(b"Password: ", now=0.0) == b""
    assert text.tick(now=0.5) == b""
    assert text.tick(now=1.2) == b"Password: "
    assert text.feed(b"ok\n", now=2.0) == b"ok\n"  # the same line, continued
    # A progress bar: one state per PARTIAL_S, each on its own line once it starts over.
    assert text.feed(b"1%", now=3.0) + text.tick(now=4.1) == b"1%"
    assert text.feed(b"\r5%\r9%", now=4.5) + text.tick(now=4.6) == b""
    assert text.tick(now=5.6) == b"\n9%"
    assert text.feed(b"\r100%\n", now=6.0) == b"\n100%\n"


LIB = Path(core.__file__).resolve().parents[1]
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
# The runner's execute alone, over records that go nowhere (no provider call).
EXECUTE = """import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from mux_job import core
class Store:
    def update(self, *args, **changes):
        return None
class Core:  # the runner's JobCore: its records, no provider call
    store = Store()
    provider = None
runner = core.Runner(Core(), "size", "token", [sys.executable, "-c", sys.argv[3]])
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
class Core:  # the runner's JobCore: its records, no provider call
    store = Store()
    provider = None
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
    code = core.Runner(Core(), "quick", "token", ["sh", "-c", "echo one; echo two >&2; echo three"]).execute(log)
    log.close()
    if code or path.read_text() != "one\\ntwo\\nthree\\n":
        lost.append((run, code, path.read_text()))
print(lost)
"""


def end_group(proc: subprocess.Popen) -> None:
    with contextlib.suppress(ProcessLookupError, PermissionError):
        os.killpg(proc.pid, signal.SIGKILL)
    with contextlib.suppress(subprocess.TimeoutExpired):
        proc.wait(timeout=5)


def test_a_job_that_writes_and_exits_at_once_keeps_all_its_output(tmp_path: Path) -> None:
    # macOS drops a terminal's unread output when its last writer closes: the runner holds one until it read.
    done = subprocess.run([sys.executable, "-B", "-c", QUICK_JOBS, str(LIB), str(tmp_path), "10"],
                          stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=120)
    assert (done.returncode, done.stdout.splitlines()[-1:]) == (0, ["[]"]), done.stderr  # none lost


def test_the_jobs_terminal_takes_the_windows_size_and_follows_it(tmp_path: Path) -> None:
    window, runner_side = os.openpty()  # the job window's terminal: the runner writes to it
    core.set_size(runner_side, struct.pack("HHHH", 40, 120, 0, 0))
    log = tmp_path / "size.log"
    proc = subprocess.Popen([sys.executable, "-B", "-c", EXECUTE, str(LIB), str(log), SIZE_JOB],
                            stdin=subprocess.DEVNULL, stdout=runner_side, stderr=subprocess.PIPE,
                            start_new_session=True)
    os.close(runner_side)
    seen = b""
    try:
        def read_until(text: bytes) -> None:
            nonlocal seen
            deadline = time.monotonic() + 10
            while text not in seen and time.monotonic() < deadline:
                if select.select([window], [], [], 0.2)[0]:
                    try:
                        seen += os.read(window, 4096)
                    except OSError:
                        break
            assert text in seen

        read_until(b"tty size 120 40")
        core.set_size(window, struct.pack("HHHH", 50, 132, 0, 0))
        read_until(b"resized 132 50")
        assert proc.wait(timeout=10) == 0, proc.stderr.read() if proc.stderr else ""
    finally:
        end_group(proc)
        os.close(window)
    assert log.read_text() == "tty size 120 40\nresized 132 50\n"


def test_runner_detaches_job_stdin_from_outer_pty(tmp_path: Path) -> None:
    # Regression (carbon-b F5): inside a real window PTY, Runner.execute must keep the job's stdout/stderr
    # on its own PTY while detaching the job's stdin (e.g. /dev/null), so unattended commands like
    # bootstrap.py do not see sys.stdin.isatty() == True in an unfocused job tab.
    log = tmp_path / "stdin.log"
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
        "    class Core:\n"
        "        store = Store()\n"
        "        provider = None\n"
        "    lg = core.Log(log_path, 100000)\n"
        "    rc = core.Runner(Core(), 'stdin', 'token', [sys.executable, '-c', job_code]).execute(lg)\n"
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
    assert done.returncode == 0, done.stderr
    assert log.read_text().strip() == "stdin_tty False stdout_tty True stderr_tty True eof True", (
        f"job inherited outer window PTY on stdin instead of detached stdin: {log.read_text()!r}")


def test_a_fast_leftover_writer_does_not_hang_the_runner(tmp_path: Path) -> None:
    # Regression (fable-b #2): with a real outer window PTY, a fast leftover writer (`yes &`) keeps the
    # job's inner PTY continuously readable after the direct child exits; the inner drain loop must obey
    # the drain deadline (or byte cap) and hang up the job's process group instead of looping forever.
    log = tmp_path / "flood.log"
    pgid_file = tmp_path / "job.pgid"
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
        "class Core:\n"
        "    store = Store()\n"
        "    provider = None\n"
        "lg = core.Log(Path(sys.argv[2]), 8192)\n"
        "rc = core.Runner(Core(), 'flood', 'token', ['sh', '-c', 'yes & sleep 0.1; exit 0']).execute(lg)\n"
        "lg.close()\n"
        "sys.exit(rc)\n"
    )
    window, runner_side = os.openpty()
    proc = subprocess.Popen([sys.executable, "-B", "-c", runner_code, str(LIB), str(log), str(pgid_file)],
                            stdin=subprocess.DEVNULL, stdout=runner_side, stderr=subprocess.PIPE,
                            start_new_session=True)
    os.close(runner_side)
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
            pytest.fail(f"mux-job runner hung draining a fast leftover writer (yes &) past "
                        f"{time.monotonic() - began:.1f}s")
        assert rc == 0, proc.stderr.read().decode(errors="replace") if proc.stderr else ""
        assert pgid_file.exists(), "runner never recorded job_pgid"
        pgid = int(pgid_file.read_text().strip())
        deadline = time.monotonic() + 5.0
        while core.group_alive(pgid) and time.monotonic() < deadline:
            time.sleep(0.05)
        assert not core.group_alive(pgid), "leftover fast writer's process group was not hung up"
    finally:
        stop.set()
        with contextlib.suppress(OSError):
            os.close(window)
        drainer.join(timeout=2.0)
        end_group(proc)
        if pgid_file.exists():
            with contextlib.suppress(ValueError, ProcessLookupError, PermissionError):
                os.killpg(int(pgid_file.read_text().strip()), signal.SIGKILL)


def test_the_state_file_watcher_wakes_on_an_atomic_replace_natively_and_by_a_forced_poll(home: Path) -> None:
    directory = home / "state/mux-job/fake"
    directory.mkdir(parents=True, mode=0o700)
    record = directory / "atomic.json"
    record.write_text(json.dumps({"state": "running"}) + "\n")
    expected_native = "kqueue" if hasattr(select, "kqueue") else "poll"
    for force_poll, expected_mode in ((False, expected_native), (True, "poll")):
        watcher = core.StateFileWatcher(directory, ["atomic"], force_poll=force_poll)
        try:
            assert watcher.mode == expected_mode
            assert not watcher.needs_keys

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
            assert woke, "atomic os.replace must wake the watcher"
            bound = 0.8 if expected_mode == "kqueue" else 1.2
            assert elapsed < bound, f"{expected_mode} woke in {elapsed:.3f}s"
        finally:
            watcher.close()


def test_the_knobs_are_the_neutral_mux_job_names(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("MUX_JOB_STOP_S", "3")
    monkeypatch.setenv("MUX_JOB_POLL_S", "9")
    jobs = core.JobCore(FakeProvider())
    assert (jobs.knob("STOP_S"), jobs.knob("POLL_S")) == (3.0, 9.0)
    assert core.knob_env() == {"MUX_JOB_STOP_S": "3", "MUX_JOB_POLL_S": "9"}


def test_a_failed_open_drops_the_record(home: Path) -> None:
    fake = provider()
    jobs = core.JobCore(fake)

    def refused(*args: object) -> None:
        raise core.job_error("fake pane run failed (command_too_long)", "command_too_long")

    fake.open_pane = refused  # type: ignore[method-assign]
    with pytest.raises(core.JobError, match="command_too_long"):
        run_job(jobs, home, "bad", "true")
    assert jobs.store.read_record("bad") is None
    assert not (home / "state/mux-job/fake/bad.log").exists()


def test_an_unknown_workspace_opens_nothing(home: Path) -> None:
    fake = provider()
    jobs = core.JobCore(fake)
    with pytest.raises(core.JobError, match="no fake workspace 'nowhere'"):
        run_job(jobs, home, "y", "true", workspace="nowhere")
    assert not [call for call in fake.calls if call[0] == "open_pane"]
    assert jobs.store.read_record("y") is None


def test_the_wait_log_is_private(home: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    # A failed codex queue logs to wait.log, 0600 like the other state files.
    monkeypatch.setenv("PATH", "/nonexistent")
    old = os.umask(0o022)
    try:
        core.JobCore(provider()).wake_codex("thread-1", "outcome")
    finally:
        os.umask(old)
    wait_log = home / "state/mux-job/fake/wait.log"
    assert "codex queue --thread thread-1 failed" in wait_log.read_text()
    assert stat.S_IMODE(wait_log.stat().st_mode) == 0o600


def test_a_codex_wake_that_fails_is_a_notice_and_never_spooled(home: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    # The lane guard is retired: nothing reads notices.jsonl, so nothing writes it; the notice goes through the
    # provider's notify, and wait.log keeps it either way.
    monkeypatch.setenv("PATH", "/nonexistent")
    fake = provider()
    jobs = core.JobCore(fake)
    spool = home / "state/lane/notices.jsonl"
    jobs.wake_codex("thread-1", "outcome line")
    assert fake.notices == [("mux-job wait could not wake Codex thread thread-1", "outcome line", "request", False,
                            False)]
    assert not spool.exists()
    # Not even when an older guard's lock is held (an installed copy left running until it is stopped).
    lock = home / "state/lane-guard/lock"
    lock.parent.mkdir(parents=True, exist_ok=True)
    with lock.open("a+") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        jobs.wake_codex("thread-1", "outcome line")
    assert not spool.exists()
    assert (home / "state/mux-job/fake/wait.log").read_text().count("codex queue --thread thread-1 failed") == 2


# End to end: the runner in the pane's own process --------------------------------------------------------------
#
# The scenarios the Rex and Herdr job suites (test_mux_rex_job, test_mux_herdr_job) ran once per provider, now once:
# the CLI in process (JobCore.main) over the running fake (fake_running_provider.py), whose panes run the runner
# (fake_job_runner.py: JobCore over the same fake, from its shared state file) in their own session, as a
# multiplexer runs a window's command. The forms each provider gives a window or tab are the contract suite's.

FAKE_SHELL = "#!/bin/sh\necho 'fake shell idle'\nexec sleep 600\n"  # the login shell a --keep-open runner execs
FAKE_CODEX = "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_CODEX_OUT.tmp\" && mv \"$FAKE_CODEX_OUT.tmp\" \"$FAKE_CODEX_OUT\"\n"
DOC = "mux-job over the running fake.\n\nIts tests."
HOUR = 3600.0
NO_PID = 99999999  # above any pid_max: a signal to it is ESRCH


@dataclass
class Done:
    returncode: int
    stdout: str
    stderr: str


class Runs:
    """mux-job over the running fake, its CLI in this process: the caller is pane `caller` of workspace ws1 (work);
    ws2 (other) is another workspace."""

    def __init__(self, home: Path, monkeypatch: pytest.MonkeyPatch, capabilities: frozenset[Capability]) -> None:
        self.home, self.monkeypatch = home, monkeypatch
        self.cwd = home / "project dir"
        self.cwd.mkdir()
        self.bin = home / "bin"
        self.bin.mkdir()
        for name, text in (("fake-shell", FAKE_SHELL), ("codex", FAKE_CODEX)):
            (self.bin / name).write_text(text)
            (self.bin / name).chmod(0o755)
        for name in ("MUX_JOB_STOP_RECORD_S", "MUX_JOB_AUTO_PRUNE"):  # the defaults, as a user's
            monkeypatch.delenv(name, raising=False)
        monkeypatch.setenv("MUX_JOB_POLL_S", "0.05")
        monkeypatch.setenv("MUX_JOB_STOP_S", "0.5")
        monkeypatch.setenv("SHELL", str(self.bin / "fake-shell"))
        monkeypatch.setenv("PATH", f"{self.bin}{os.pathsep}{os.environ.get('PATH', '')}")
        monkeypatch.setenv("FAKE_CODEX_OUT", str(home / "codex.out"))
        monkeypatch.setenv("FAKE_RUNNING_STATE", str(home / "fake/provider.json"))
        (home / "fake").mkdir()
        self.provider = RunningProvider(home / "fake/provider.json", error=core.job_error, capabilities=capabilities,
                                        workspaces={"ws1": "work", "ws2": "other"}, create=True)
        self.caller = self.provider.add_pane("caller")
        self.provider.own = self.caller
        monkeypatch.setenv("FAKE_PANE_ID", self.caller)
        self.jobs = core.JobCore(self.provider, DOC, RUNNER)
        self.dir = home / "state/mux-job/fake"

    def cli(self, *args: str, **env: str) -> Done:
        """mux-job in this process (`env`: what the call's environment adds; "" unsets)."""
        out, err = io.StringIO(), io.StringIO()
        with self.monkeypatch.context() as patched:
            for key, value in env.items():
                if value:
                    patched.setenv(key, value)
                else:
                    patched.delenv(key, raising=False)
            saved, self.provider.own = self.provider.own, os.environ.get("FAKE_PANE_ID") or None
            try:
                with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                    try:
                        code = self.jobs.main(list(args))
                    except SystemExit as exited:
                        code = exited.code if isinstance(exited.code, int) else 1
            finally:
                self.provider.own = saved
        return Done(code, out.getvalue(), err.getvalue())

    def process(self, *args: str, timeout: float = 60, **env: str) -> Done:
        """mux-job as its own process (fake_job_runner.py), for what a wait does to its process."""
        run_env = {**os.environ, **env}
        done = subprocess.run([sys.executable, "-B", str(RUNNER), *args], env={k: v for k, v in run_env.items() if v},
                              capture_output=True, text=True, timeout=timeout, check=False)
        return Done(done.returncode, done.stdout, done.stderr)

    def run_job(self, name: str, *command: str, extra: tuple[str, ...] = (), **env: str) -> Done:
        done = self.cli("run", name, "--cwd", str(self.cwd), *extra, "--", *command, **env)
        assert done.returncode == 0, done.stdout + done.stderr
        return done

    def wait(self, *names: str) -> str:
        """What `mux-job wait NAMES --foreground` prints."""
        return self.jobs.wait_for(list(names), 1) + "\n"

    def files(self, name: str, suffix: str) -> Path:
        return self.dir / f"{name}{suffix}"

    def record(self, name: str) -> dict[str, Any]:
        return json.loads(self.files(name, ".json").read_text())

    def names(self) -> list[str]:
        return sorted(path.stem for path in self.dir.glob("*.json"))

    def calls(self, name: str) -> list[tuple[Any, ...]]:
        return [call for call in self.provider.refresh().calls if call[0] == name]

    def output(self, pane: str) -> str:
        return self.provider.output(pane).decode(errors="replace")

    def is_open(self, pane: str) -> bool:
        return pane in self.provider.refresh().table

    def wait_for(self, check: Any, timeout: float = 10.0, what: str = "condition") -> Any:
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(0.05)
        pytest.fail(f"timed out waiting for {what}")

    def started(self, name: str) -> int:
        """The job's process group, once its runner named it."""
        return int(self.wait_for(lambda: self.record(name).get("job_pgid"), what=f"{name}'s process group"))

    def states(self, pane: str) -> list[str]:
        return [row["state"] for row in self.provider.refresh().sidebar if row["pane"] == pane]

    def open_lane(self, lane: str, generation: str = "g1", suffix: str = ".lane") -> Path:
        """A lane open on this machine: its start record in its lane directory (<state>/lane/<lane>/.meta/lane.json,
        #234 13d; a lane forwarded here from another machine has one too)."""
        directory = self.home / "state/lane" / lane / ".meta"
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / {".lane": "lane.json"}[suffix]
        path.write_text(json.dumps({"lane": lane, "generation": generation, "pane_id": "ws1:lane"}))
        return path

    def fabricate(self, name: str, state: str, age_s: float, **fields: object) -> dict[str, Any]:
        """A finished job's record (and a log of `log_bytes`) written by hand, `age_s` after its end."""
        self.dir.mkdir(parents=True, exist_ok=True, mode=0o700)
        ended = time.time() - age_s
        data: dict[str, Any] = {"backend": "fake", "name": name, "token": f"t-{name}", "state": state, "summary": "sh",
                                "created_at": ended - 5, "started_at": ended - 5, "ended_at": ended,
                                "exit_code": 0 if state == "done" else 1, "cwd": str(self.cwd), "command": ["true"],
                                "keep_open": False, "notify": False}
        data.update(fields)
        data = {key: value for key, value in data.items() if value is not None}
        log_bytes = int(data.pop("log_bytes", 10))
        (self.dir / f"{name}.json").write_text(json.dumps(data))
        (self.dir / f"{name}.log").write_text("x" * log_bytes)
        return data

    def cleanup(self) -> None:
        self.provider.cleanup()
        for path in self.dir.glob("*.json") if self.dir.is_dir() else []:
            with contextlib.suppress(ValueError, OSError):
                pgid = json.loads(path.read_text()).get("job_pgid")
                if pgid:
                    os.killpg(int(pgid), signal.SIGKILL)


@pytest.fixture
def runs(home: Path, monkeypatch: pytest.MonkeyPatch, signals: None) -> Iterator[Runs]:
    made = Runs(home, monkeypatch, frozenset())
    try:
        yield made
    finally:
        made.cleanup()


@pytest.fixture
def status_runs(home: Path, monkeypatch: pytest.MonkeyPatch, signals: None) -> Iterator[Runs]:
    """The same, over a provider with the program-status capability (Rex's)."""
    made = Runs(home, monkeypatch, frozenset({Capability.PROGRAM_STATUS}))
    try:
        yield made
    finally:
        made.cleanup()


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(state) and not state.startswith("Z")  # a zombie is gone too


def children(pid: int) -> list[int]:
    rows = subprocess.run(["ps", "-A", "-o", "pid=", "-o", "ppid="], capture_output=True, text=True).stdout
    return [int(child) for child, parent in (row.split() for row in rows.splitlines() if row.strip())
            if int(parent) == pid]


def stubborn_group() -> int:
    """A process ignoring SIGTERM and SIGHUP in its own process group (pgid == pid), orphaned so init reaps it once
    killed: its PID."""
    ignorer = (f"{shlex.quote(sys.executable)} -c 'import signal, time; "
               "signal.signal(signal.SIGTERM, signal.SIG_IGN); signal.signal(signal.SIGHUP, signal.SIG_IGN); "
               "time.sleep(600)'")
    out = subprocess.run([sys.executable, "-c", "import subprocess, sys; "
                          "p = subprocess.Popen(sys.argv[1], shell=True, start_new_session=True, "
                          "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL); "
                          "print(p.pid)", f"exec {ignorer}"], capture_output=True, text=True, check=True, timeout=30)
    time.sleep(0.5)  # its handlers are set
    return int(out.stdout.strip())


def mode(path: Path) -> int:
    return stat.S_IMODE(path.stat().st_mode)


# run and wait ------------------------------------------------------------------------------------------------

def test_a_job_records_its_result_and_its_runner_closes_its_pane(runs: Runs) -> None:
    started = runs.run_job("build", "sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok")
    log, result = runs.files("build", ".log"), runs.files("build", ".result")
    record = runs.record("build")
    pane, token = record["pane_id"], record["token"]
    assert f"started job build: sh in pane job-build ({pane}, workspace ws1)" in started.stdout
    assert f"log: {log}\nresult: {result}\n" in started.stdout
    [launched] = runs.provider.refresh().launched
    # Only the runner, with the knobs set here and the state directory: it reads the command from the record (no
    # arguments in a process listing, no secret on a typed line).
    assert launched["argv"] == [sys.executable, "-B", str(RUNNER), "runner", "build", "--token", token]
    assert {key: launched["env"].get(key) for key in ("XDG_STATE_HOME", "MUX_JOB_POLL_S", "MUX_JOB_CLOSE_DELAY_S")} == {
        "XDG_STATE_HOME": str(runs.home / "state"), "MUX_JOB_POLL_S": "0.05", "MUX_JOB_CLOSE_DELAY_S": "0"}
    assert "hunter2" not in json.dumps(launched)
    assert record["command"] == ["sh", "-c", "echo compiling; echo 'secret=hunter2' >&2; echo ok"]
    waited = runs.wait("build")
    text = result.read_text()
    assert waited.rstrip("\n") == text.rstrip("\n")
    assert re.match(r"^mux-job build: exit 0 after \d+\.\d s \(sh\)\n", text)
    assert "last 3 lines of output:\n  compiling\n  secret=hunter2\n  ok\nRESULT: done\n" in text
    assert text.endswith("RESULT: done\n")
    assert log.read_text() == "compiling\nsecret=hunter2\nok\n"
    assert mode(runs.dir) == 0o700
    for path in (log, result, runs.files("build", ".json")):
        assert mode(path) == 0o600, path
    record = runs.record("build")
    assert (record["state"], record["exit_code"], record["pane_id"]) == ("done", 0, pane)
    # Auto-close: the runner closed its own pane after exit 0, after its reports (running, then finished).
    runs.wait_for(lambda: not runs.is_open(pane), what="the pane to close")
    assert [call[1] for call in runs.calls("close_pane")] == [pane]
    sidebar = [row for row in runs.provider.sidebar if row["pane"] == pane]
    assert [row["state"] for row in sidebar] == ["working", "done"]
    assert sidebar[0]["title"].startswith("job-build: sh running since")
    assert sidebar[1]["title"].startswith("job-build: sh finished at")
    for row in sidebar:
        assert "hunter2" not in row["text"] + row["title"]
        assert row["text"].startswith("build: sh ")
    assert runs.calls("events") == []  # the wait watches the records, never the multiplexer
    listing = runs.cli("status")
    assert re.match(rf"^build\tdone \(exit 0, \d+\.\d s\)\tsh\tpane closed\towner {runs.caller}\t"
                    r"log: mux-job log build\n$", listing.stdout)
    assert (record["owner_pane"], "owner_lane" in record) == (runs.caller, False)
    rows = json.loads(runs.cli("status", "build", "--json").stdout)["jobs"]
    assert (rows[0]["state"], rows[0]["window_open"], rows[0]["result"], rows[0]["pane_id"]) == (
        "done", False, str(result), pane)


@pytest.mark.parametrize("status", [True, False], ids=["program-status", "without"])
def test_a_failed_job_reports_then_closes_its_pane(home: Path, monkeypatch: pytest.MonkeyPatch, signals: None,
                                                    status: bool) -> None:
    runs = Runs(home, monkeypatch, frozenset({Capability.PROGRAM_STATUS} if status else ()))
    try:
        runs.run_job("tests", "sh", "-c", "echo 'FAILED 2 tests'; exit 3", extra=("--notify",) if status else ())
        pane = runs.record("tests")["pane_id"]
        waited = runs.wait("tests")
        assert "mux-job tests: exit 3 after" in waited
        assert waited.endswith("  FAILED 2 tests\nRESULT: BLOCKED exit 3\n"), waited
        # The error report (and the notification) first, then the runner closes its own pane; log and result stay.
        runs.wait_for(lambda: not runs.is_open(pane), what="the failed job's pane to close")
        calls = runs.provider.calls
        assert [call[1] for call in calls if call[0] == "close_pane"] == [pane]
        closed = calls.index(("close_pane", pane))
        assert calls.index(("sidebar_status", "error")) < closed
        assert calls.index(("notify", "Job tests failed")) < closed
        assert runs.states(pane) == ["working", "error"]
        error = [row for row in runs.provider.sidebar if row["pane"] == pane][-1]
        assert "tests: sh failed at" in error["text"]
        [(title, body, sound, _, _)] = runs.provider.notices
        assert (title, sound) == ("Job tests failed", "request") and "tests: sh failed at" in body
        out = runs.output(pane)
        assert "closing this pane (the log and result stay: mux-job log tests)" in out
        assert "fake shell idle" not in out
        assert runs.files("tests", ".log").exists() and runs.files("tests", ".result").exists()
        assert re.match(r"^tests\tfailed \(exit 3, .*\)\tsh\tpane closed\t", runs.cli("status", "tests").stdout)
        cleaned = runs.cli("clean")
        assert cleaned.returncode == 0, cleaned.stderr
        assert cleaned.stdout == "tests: failed; no pane; removed tests.log, tests.result, tests.json\n"
        assert runs.cli("status").stdout == ""
    finally:
        runs.cleanup()


def test_keep_open_keeps_a_failed_pane_until_clean(runs: Runs) -> None:
    runs.run_job("tests", "sh", "-c", "exit 3", extra=("--keep-open",))
    pane = runs.record("tests")["pane_id"]
    assert "RESULT: BLOCKED exit 3" in runs.wait("tests")
    runs.wait_for(lambda: "fake shell idle" in runs.output(pane), what="the login shell")
    assert runs.is_open(pane)
    assert runs.calls("close_pane") == []
    assert "this pane stays open (--keep-open; close it: mux-job clean tests)" in runs.output(pane)
    assert re.match(r"^tests\tfailed \(exit 3, .*\)\tsh\tpane open\t", runs.cli("status", "tests").stdout)
    cleaned = runs.cli("clean", "tests")
    assert cleaned.stdout == "tests: failed; pane closed; removed tests.log, tests.result, tests.json\n"
    assert not runs.is_open(pane)


def test_keep_open_and_clean_keep_files(runs: Runs) -> None:
    runs.run_job("docs", "true", extra=("--keep-open",))
    pane = runs.record("docs")["pane_id"]
    runs.wait("docs")
    runs.wait_for(lambda: "fake shell idle" in runs.output(pane), what="the login shell")
    assert runs.is_open(pane)
    cleaned = runs.cli("clean", "docs", "--keep-files")
    assert cleaned.stdout == "docs: done; pane closed; files kept\n"
    assert runs.files("docs", ".result").exists()


def test_a_running_job_is_refused_and_a_finished_one_replaced(runs: Runs) -> None:
    gate = runs.home / "gate"
    runs.run_job("api", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done; exit 1",
                 extra=("--keep-open",))
    first = runs.record("api")["pane_id"]
    again = runs.cli("run", "api", "--", "true")
    assert again.returncode == 1
    assert "api is still" in again.stderr and "mux-job stop api" in again.stderr
    gate.touch()
    runs.wait("api")
    runs.wait_for(lambda: "fake shell idle" in runs.output(first), what="the login shell")
    replaced = runs.run_job("api", "sh", "-c", "echo second")
    assert "(closed the pane of its previous run, failed)" in replaced.stdout
    assert not runs.is_open(first)
    assert "  second\nRESULT: done" in runs.wait("api")


def test_the_runner_takes_its_command_from_the_record(runs: Runs) -> None:
    # Nothing but the record names the command: a launch without one runs exactly the recorded argv.
    runs.run_job("argv", "sh", "-c", "printf '%s|' \"$@\"", "argv0", "a b", "$HOME", "*")
    runs.wait("argv")
    assert runs.files("argv", ".log").read_text() == "a b|$HOME|*|"


def test_wait_on_several_reports_the_first_and_the_rest(runs: Runs) -> None:
    gate = runs.home / "gate"
    runs.run_job("fast", "sh", "-c", "echo quick")
    runs.run_job("slow", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
    waited = runs.wait("fast", "slow")
    assert "mux-job fast: exit 0" in waited
    assert waited.endswith("Still running: slow; wait on them: mux-job wait slow\n"), waited
    timed = runs.jobs.wait_for(["slow"], 0.005)
    assert "mux-job wait: slow still running after 0.005 min." in timed
    gate.touch()
    assert "mux-job slow: exit 0" in runs.wait("slow")


@pytest.mark.parametrize("poll", ["native", "stat-poll"])
def test_a_wait_watches_the_records_with_no_child_and_wakes_at_once(runs: Runs, poll: str) -> None:
    """The wait watches the jobs' own records (mux_job.core.StateFileWatcher: kqueue on macOS, a stat poll elsewhere),
    no multiplexer connection: no child process, woken well before its 5 s backstop (and its 30 s poll), by the job's
    end or by any rewrite of its record (a --keep-open job's pane stays open)."""
    gate = runs.home / "gate"
    runs.run_job("ev", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done", extra=("--keep-open",))
    extra = {"MUX_JOB_WAIT_STAT_POLL": "1"} if poll == "stat-poll" else {}
    for round in ("the end", "a rewrite"):
        waiter = subprocess.Popen([sys.executable, "-B", str(RUNNER), "wait", "ev", "--foreground"],
                                  env={**os.environ, "MUX_JOB_POLL_S": "30", **extra}, text=True,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
        try:
            time.sleep(0.8)  # the waiter is parked on its watcher
            assert children(waiter.pid) == [], "mux-job wait must spawn 0 child processes"
            began = time.monotonic()
            if round == "the end":
                gate.touch()
            else:
                record = runs.files("ev", ".json")
                record.write_text(record.read_text())
            out, err = waiter.communicate(timeout=20)
        finally:
            end_group(waiter)
        assert waiter.returncode == 0, err
        assert time.monotonic() - began < 3.0, f"{round}: woken by the record, not the backstop"
        assert "mux-job ev: exit 0" in out, err
    assert runs.calls("events") == []


def test_wait_modes_the_async_refusal_and_a_codex_thread(runs: Runs) -> None:
    runs.run_job("unit", "true")
    runs.wait("unit")
    missing = runs.process("wait", "unit", CLAUDE_CODE_SESSION_ID="", CODEX_THREAD_ID="")
    assert missing.returncode == 2 and "no Codex thread" in missing.stderr
    implied = runs.process("wait", "unit", "--timeout-min", "1", CLAUDE_CODE_SESSION_ID="s1")
    assert implied.returncode == 0, implied.stderr
    assert "RESULT: done" in implied.stdout
    for names, skipped in (({}, False), ({"LANE_ASYNC_OK": "1"}, True), ({"LANE_ASYNC_OK": "0"}, False)):
        command = f"{shlex.quote(sys.executable)} -B {shlex.quote(str(RUNNER))} wait unit --foreground & wait"
        done = subprocess.run(["sh", "-c", command], env={**os.environ, **names}, text=True, capture_output=True,
                              timeout=30)
        if skipped:  # LANE_ASYNC_OK=1 skips the check
            assert "RESULT: done" in done.stdout, done.stderr
            assert "refused" not in done.stderr
        else:
            assert "refused: this runs as `... &`" in done.stderr
            assert "LANE_ASYNC_OK=1 skips this check" in done.stderr
            assert "RESULT" not in done.stdout
    unknown = runs.process("wait", "nope", "--foreground")
    assert unknown.returncode == 1 and "no job named nope" in unknown.stderr
    armed = runs.process("wait", "unit", "--thread", "thread-9")
    assert armed.returncode == 0, armed.stderr
    assert "armed: mux-job wait unit wakes Codex thread thread-9" in armed.stdout
    out = runs.home / "codex.out"
    runs.wait_for(out.exists, what="codex queue")
    assert out.read_text().splitlines()[:4] == ["queue", "--thread", "thread-9", "--message"]
    assert "RESULT: done" in out.read_text()


@pytest.mark.parametrize("signum", [signal.SIGTERM, signal.SIGINT, signal.SIGHUP], ids=lambda signum: signum.name)
def test_a_foreground_wait_ends_cleanly_on_a_signal_and_leaves_the_job(runs: Runs, signum: signal.Signals) -> None:
    runs.run_job("long", "sleep", "600")
    runs.started("long")
    ready = runs.home / "waiter.ready"
    waiter_script = (
        "import os, runpy, signal, sys\n"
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
        f"sys.argv = [{str(RUNNER)!r}, 'wait', 'long', '--foreground']\n"
        f"runpy.run_path({str(RUNNER)!r}, run_name='__main__')\n")
    waiter = subprocess.Popen([sys.executable, "-B", "-c", waiter_script],
                              env={**os.environ, "MUX_JOB_POLL_S": "30", "MUX_JOB_WAIT_READY": str(ready)},
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
    try:
        runs.wait_for(ready.exists, what="the waiter's signal handlers")
        os.kill(waiter.pid, signum)
        out, err = waiter.communicate(timeout=20)
    finally:
        end_group(waiter)
    assert waiter.returncode == 0, err
    assert f"stopped by {signum.name}; the jobs were not touched" in out
    assert runs.record("long")["state"] == "running"
    assert runs.calls("events") == []


# notices -----------------------------------------------------------------------------------------------------

def test_with_program_status_notify_tells_the_end_and_a_stop_stays_quiet(status_runs: Runs) -> None:
    runs = status_runs
    runs.run_job("oknote", "sh", "-c", "echo 'secret=hunter2'; echo done", extra=("--notify",))
    ok = runs.record("oknote")["pane_id"]
    runs.wait("oknote")
    runs.wait_for(lambda: not runs.is_open(ok), what="oknote's pane to close")
    assert runs.states(ok) == ["working", "done"]
    runs.run_job("failnote", "sh", "-c", "echo 'secret=hunter2'; exit 4", extra=("--notify",))
    fail = runs.record("failnote")["pane_id"]
    runs.wait("failnote")
    runs.wait_for(lambda: not runs.is_open(fail), what="failnote's pane to close")
    assert runs.states(fail) == ["working", "error"]
    [(done_title, done_body, _, _, _), (fail_title, fail_body, _, _, _)] = runs.provider.notices
    assert (done_title, fail_title) == ("Job oknote done", "Job failnote failed")
    assert "oknote: sh finished at" in done_body and "failnote: sh failed at" in fail_body and "exit 4" in fail_body
    assert "hunter2" not in done_body + fail_body
    assert not (runs.home / "state/lane/notices.jsonl").exists()
    # A deliberate stop of a --notify job stays quiet: its status cleared, no notification.
    runs.run_job("stopnote", "sleep", "600", extra=("--notify",))
    stopped = runs.record("stopnote")["pane_id"]
    runs.started("stopnote")
    assert runs.cli("stop", "stopnote").returncode == 0
    assert runs.states(stopped) == ["working", "clear"]
    assert len(runs.provider.notices) == 2


# status, log, stop -------------------------------------------------------------------------------------------

def test_stop_reads_the_record_first_with_no_provider_call_when_already_finished(runs: Runs) -> None:
    runs.dir.mkdir(parents=True, mode=0o700)
    cases = (
        ("already-done", {"state": "done", "exit_code": 0, "pane_id": "ws1:p91"}),
        ("already-stopped", {"state": "stopped", "exit_code": 143, "stopped_at": time.time() - 5,
                             "pane_id": "ws1:p92"}),
        ("stopped-at-mark", {"state": "running", "stopped_at": time.time() - 5, "runner_pid": None,
                             "pane_id": "ws1:p93"}),
        ("dead-runner", {"state": "running", "runner_pid": 999999, "pane_id": "ws1:p94"}),
    )
    for name, extra in cases:
        record = {"backend": "fake", "name": name, "token": "deadbeef", "workspace_id": "ws1",
                  "cwd": str(runs.cwd), "command": ["true"], "summary": "true", "keep_open": False,
                  "created_at": time.time() - 10, **extra}
        runs.files(name, ".json").write_text(json.dumps(record))
        before = len(runs.provider.refresh().calls)
        done = runs.cli("stop", name)
        assert done.returncode == 0, done.stdout + done.stderr
        assert "already " in done.stdout
        assert len(runs.provider.refresh().calls) == before, f"stop {name} must not call the provider"


def test_stop_kills_the_process_group_and_closes_the_pane(runs: Runs) -> None:
    marker = runs.home / "child.pid"
    # `exec sleep`, not `wait`: macOS's /bin/sh (bash) can see its background child die of the group's SIGTERM
    # and return 0 from `wait` before it acts on its own SIGTERM, so the job would end "stopped (exit 0)".
    runs.run_job("server", "sh", "-c", f"sleep 600 & echo $! > {shlex.quote(str(marker))}; exec sleep 600")
    pane = runs.record("server")["pane_id"]
    runs.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the job to start")
    runs.started("server")
    grandchild = int(marker.read_text())
    assert re.match(rf"^server\trunning \(.*\)\tsh\tpane open\towner {runs.caller}\twait: ",
                    runs.cli("status", "server").stdout)
    done = runs.cli("stop", "server")
    assert done.returncode == 0, done.stdout + done.stderr
    assert re.match(r"^server: stopped \(exit 143\); pane closed; log ", done.stdout)
    record = runs.record("server")
    assert (record["state"], record["exit_code"]) == ("stopped", 143)
    assert runs.files("server", ".result").read_text().endswith("RESULT: BLOCKED exit 143\n")
    runs.wait_for(lambda: not alive(grandchild), what="the background child to die with its group")
    assert not runs.is_open(pane)
    assert runs.states(pane) == ["working", "clear"]
    assert runs.provider.notices == []  # a stop shows nothing
    assert "already stopped" in runs.cli("stop", "server").stdout


def test_a_job_that_ends_on_its_own_during_a_stop_keeps_its_own_exit_code(runs: Runs) -> None:
    # The ordering behind `stopped (exit 0)` under load: the job's command ends by itself (here its `wait`
    # returns 0 once its background child is gone) before the stop's signal, and its runner records that end
    # only after the stop marked the record. The stop reports the job's own exit, never a made-up 143, and the
    # run is never done. A paused runner, resumed once the record carries the stop, pins the ordering.
    marker = runs.home / "child.pid"
    runs.run_job("server", "sh", "-c", f"sleep 600 & echo $! > {shlex.quote(str(marker))}; wait")
    runs.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the job to start")
    pgid = runs.started("server")
    runner = runs.record("server")["runner_pid"]
    os.kill(runner, signal.SIGSTOP)
    try:
        os.kill(int(marker.read_text()), signal.SIGKILL)  # the background child ends, not through the stop
        runs.wait_for(lambda: not alive(pgid), what="the job's own command to exit")
        resumed = threading.Event()

        def resume_once_stopping() -> None:
            deadline = time.monotonic() + 60
            try:
                while time.monotonic() < deadline and not runs.record("server").get("stopping_at"):
                    time.sleep(0.05)
                resumed.set()
            finally:
                os.kill(runner, signal.SIGCONT)

        threading.Thread(target=resume_once_stopping, daemon=True).start()
        done = runs.cli("stop", "server")
    finally:
        with contextlib.suppress(ProcessLookupError):
            os.kill(runner, signal.SIGCONT)
    assert resumed.is_set()
    assert done.returncode == 0, done.stdout + done.stderr
    assert re.match(r"^server: stopped \(exit 0\); pane closed; log ", done.stdout)
    record = runs.record("server")
    assert (record["state"], record["exit_code"]) == ("stopped", 0)
    assert runs.files("server", ".result").read_text().endswith("RESULT: BLOCKED stopped (exit 0)\n")


def test_stop_kills_a_grandchild_that_ignores_sigterm(runs: Runs) -> None:
    # The direct child dies on SIGTERM, a member of its group ignores it.
    marker = runs.home / "gc.pid"
    ignorer = (f"{shlex.quote(sys.executable)} -c 'import signal, time; signal.signal(signal.SIGTERM, signal.SIG_IGN); "
               "time.sleep(600)'")
    runs.run_job("stubborn", "sh", "-c", f"{ignorer} >/dev/null 2>&1 & echo $! > {shlex.quote(str(marker))}; wait")
    runs.wait_for(lambda: marker.exists() and marker.read_text().strip(), what="the grandchild")
    pgid = runs.started("stubborn")
    grandchild = int(marker.read_text())
    assert os.getpgid(grandchild) == pgid
    time.sleep(0.3)  # the grandchild has set its SIGTERM handler
    done = runs.cli("stop", "stubborn", MUX_JOB_STOP_S="0.3")
    assert done.returncode == 0, done.stdout + done.stderr
    runs.wait_for(lambda: not alive(grandchild), timeout=5, what="SIGKILL to reach the grandchild")
    assert runs.record("stubborn")["state"] == "stopped"


def test_a_caught_stop_or_hangup_is_never_result_done(runs: Runs) -> None:
    # The job traps the signal and exits 0.
    runs.run_job("graceful", "sh", "-c", "trap 'exit 0' TERM; echo up; while :; do sleep 0.05; done")
    graceful = runs.record("graceful")["pane_id"]
    runs.wait_for(lambda: "up" in runs.files("graceful", ".log").read_text(), what="the job to start")
    assert runs.cli("stop", "graceful").returncode == 0
    record = runs.record("graceful")
    assert (record["state"], record["exit_code"]) == ("stopped", 0)
    assert runs.files("graceful", ".result").read_text().endswith("RESULT: BLOCKED stopped (exit 0)\n")
    assert runs.states(graceful) == ["working", "clear"]
    runs.run_job("hup", "sh", "-c", "trap 'exit 0' HUP; echo up; while :; do sleep 0.05; done")
    hup = runs.record("hup")["pane_id"]
    runs.wait_for(lambda: "up" in runs.files("hup", ".log").read_text(), what="the job to start")
    runs.provider.hang_up(hup)  # the user closes the pane
    waited = runs.wait("hup")
    assert waited.endswith("RESULT: BLOCKED gone (exit 0)\n"), waited
    assert runs.record("hup")["state"] == "gone"
    assert "done" not in runs.states(hup)
    assert "Job hup done" not in [title for title, *_ in runs.provider.refresh().notices]


def test_stop_escalates_on_a_group_the_runner_names_after_the_stop_read_the_record(runs: Runs) -> None:
    # The race: the runner records job_pgid just after `stop` read the record without it. The group ignores
    # SIGTERM and SIGHUP; the stop still kills it.
    runs.dir.mkdir(parents=True, mode=0o700)
    path = runs.files("race", ".json")
    path.write_text(json.dumps({"backend": "fake", "name": "race", "token": "abad1dea", "cwd": str(runs.cwd),
                                "command": ["sh"], "summary": "sh", "keep_open": False, "state": "running",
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
    try:
        done = runs.cli("stop", "race", MUX_JOB_STOP_S="0.3")
        thread.join(5)
        assert named.is_set()
        assert done.returncode == 0, done.stdout + done.stderr
        runs.wait_for(lambda: not alive(pid), timeout=5, what="SIGKILL to reach the late-named group")
        assert runs.record("race")["state"] == "stopped"
    finally:
        with contextlib.suppress(ProcessLookupError):
            os.killpg(pid, signal.SIGKILL)


def test_a_stop_before_the_runner_starts_runs_nothing_and_a_late_runner_honors_it(runs: Runs) -> None:
    token = "feedc0de"
    runs.dir.mkdir(parents=True, mode=0o700)
    marker = runs.home / "ran"
    record = {"backend": "fake", "name": "early", "token": token, "cwd": str(runs.cwd),
              "command": ["sh", "-c", f"touch {shlex.quote(str(marker))}"], "summary": "sh", "keep_open": False,
              "created_at": time.time() - 2, "state": "starting"}
    runs.files("early", ".json").write_text(json.dumps(record))
    stopped = runs.cli("stop", "early")
    assert stopped.returncode == 0, stopped.stdout + stopped.stderr
    assert "early: stopped (exit 143)" in stopped.stdout
    row = json.loads(runs.cli("status", "early", "--json").stdout)["jobs"][0]
    assert (row["state"], row["exit_code"]) == ("stopped", 143)
    assert row["duration_s"] >= 1.0
    assert re.match(r"^early\tstopped \(exit 143, \d+\.\d s\)", runs.cli("status", "early").stdout)
    late = runs.process("runner", "early", "--token", token, FAKE_PANE_ID="")
    assert late.returncode == 143, late.stdout + late.stderr
    assert "stopped by mux-job stop before it started; not running it" in late.stdout
    assert not marker.exists()
    after = runs.record("early")
    assert (after["state"], after["exit_code"]) == ("stopped", 143)
    assert after.get("runner_pid") is None
    assert runs.files("early", ".result").read_text().endswith("RESULT: BLOCKED exit 143\n")


def test_the_job_writes_to_a_terminal_colors_in_the_pane_plain_lines_in_the_log(runs: Runs) -> None:
    # Python block-buffers a pipe: on its terminal it prints line by line, its lines come while it runs.
    script = ("import os, sys, time\n"
              "print('\\x1b[1;32mgreen\\x1b[0m' if sys.stdout.isatty() and sys.stderr.isatty() else 'no tty')\n"
              "print('size', *os.get_terminal_size(1))\n"
              "print('NO_COLOR=' + os.environ.get('NO_COLOR', '(unset)'))\n"
              "print('pagers', os.environ.get('PAGER'), os.environ.get('GIT_PAGER'))\n"
              "print('progress 10%\\rprogress 100%')\n"
              "print('on stderr', file=sys.stderr)\n"
              "time.sleep(600)\n")
    runs.run_job("tty", sys.executable, "-c", script, NO_COLOR="1", PAGER="less", GIT_PAGER="less")
    pane = runs.record("tty")["pane_id"]
    runs.wait_for(lambda: "on stderr" in runs.output(pane), what="the job's output in its pane")
    # Unchanged: the colors, the terminal's CRLF, the progress bar's CR.
    raw = runs.provider.output(pane)
    assert b"\x1b[1;32mgreen\x1b[0m\r\n" in raw
    assert b"progress 10%\rprogress 100%\r\n" in raw
    expected = "green\nsize 80 24\nNO_COLOR=1\npagers cat cat\nprogress 100%\non stderr\n"
    log = runs.files("tty", ".log")
    runs.wait_for(lambda: log.read_text() == expected, what=f"the plain log, now {log.read_text()!r}")
    assert runs.cli("log", "tty", "--lines", "2").stdout == "progress 100%\non stderr\n"
    assert runs.cli("stop", "tty").returncode == 0
    assert runs.record("tty")["state"] == "stopped"
    assert "  progress 100%\n  on stderr\nRESULT: BLOCKED exit 143" in runs.files("tty", ".result").read_text()


def test_a_grandchild_writing_to_stdout_does_not_hold_the_runner(runs: Runs) -> None:
    # The direct child exits, a grandchild keeps writing to the terminal.
    runs.run_job("chatty", "sh", "-c", "(while :; do echo tick; sleep 0.05; done) & echo started; exit 0")
    began = time.monotonic()
    waited = runs.wait("chatty")
    assert time.monotonic() - began < 10.0
    assert waited.endswith("RESULT: done\n"), waited
    # Its terminal went away with the runner: the grandchild still writing to it hung up.
    pgid = runs.record("chatty")["job_pgid"]
    runs.wait_for(lambda: not core.group_alive(pgid), what="the grandchild's hangup")
    assert runs.record("chatty")["state"] == "done"


def test_a_reused_runner_pid_is_gone_and_stop_never_signals_an_unrelated_group(runs: Runs) -> None:
    # Regression (fable-b #5): after a reboot or killed runner, a stale running record whose runner_pid
    # and job_pgid were reused by an unrelated process must report state `gone`, never signal that
    # process group on `stop`, be prunable when expired, and not block `run` from reusing the name.
    runs.run_job("stale", "sleep", "600")
    old_pgid = runs.started("stale")
    rec = runs.record("stale")
    old_runner = rec["runner_pid"]
    # Positive control: while the real runner is alive, the job is running and cannot be replaced.
    assert runs.cli("run", "stale", "--cwd", str(runs.cwd), "--", "true").returncode != 0
    # Simulate a killed runner / reboot: kill the real processes without running `stop`.
    for target_pid in (old_pgid, old_runner):
        with contextlib.suppress(ProcessLookupError, PermissionError):
            os.killpg(target_pid, signal.SIGKILL)
    runs.wait_for(lambda: not alive(old_runner) and not core.group_alive(old_pgid), what="old job exit")
    unrelated = subprocess.Popen(["sleep", "600"], start_new_session=True)
    try:
        old_ts = time.time() - 10 * 86400
        lstart_re = re.compile(r"^[A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d \d{4}$")
        for key, value in list(rec.items()):
            if isinstance(value, str) and lstart_re.match(value.strip()):
                rec[key] = "Thu Jan  1 00:00:00 1970"
        rec.update(runner_pid=unrelated.pid, job_pgid=unrelated.pid, started_at=old_ts, created_at=old_ts,
                   state="running")
        runs.files("stale", ".json").write_text(json.dumps(rec))
        status = runs.cli("status", "--json")
        assert status.returncode == 0, status.stdout + status.stderr
        rows = {row["name"]: row for row in json.loads(status.stdout)["jobs"]}
        assert rows["stale"]["state"] == "gone", f"reused PID misreported as {rows['stale']['state']!r}"
        stopped = runs.cli("stop", "stale")
        assert stopped.returncode == 0, stopped.stdout + stopped.stderr
        assert unrelated.poll() is None, "mux-job stop killed an unrelated process group via reused PID"
        pruned = runs.cli("prune", "--dry-run")
        assert pruned.returncode == 0, pruned.stdout + pruned.stderr
        assert "stale: gone" in pruned.stdout, f"expired reused-PID job was not prunable: {pruned.stdout!r}"
        # Its pane gone (the state after a reboot): `run` reuses the name.
        runs.provider.refresh()
        with runs.provider.synced():
            runs.provider.table.pop(rec["pane_id"], None)
        replaced = runs.cli("run", "stale", "--cwd", str(runs.cwd), "--", "true")
        assert replaced.returncode == 0, replaced.stdout + replaced.stderr
        runs.wait("stale")
        assert unrelated.poll() is None, "unrelated process group must remain alive throughout"
    finally:
        end_group(unrelated)


def test_ctrl_c_reaches_the_job(runs: Runs) -> None:
    # SIGINT to the job's group stands in for Ctrl-C typed in its pane: the runner must not leave SIGINT ignored in
    # the job (an ignored signal survives exec).
    runs.run_job("hold", "sleep", "600")
    os.killpg(runs.started("hold"), signal.SIGINT)
    assert "RESULT: BLOCKED exit 130" in runs.wait("hold")
    assert runs.record("hold")["state"] == "failed"


def test_the_log_rotates_at_its_cap_and_its_tail_reads_the_last_lines(runs: Runs) -> None:
    script = "i=0; while [ $i -lt 400 ]; do echo \"line $i $(printf '%040d' 0)\"; i=$((i+1)); done"
    runs.run_job("big", "sh", "-c", script, MUX_JOB_LOG_MAX_BYTES="8192")
    runs.wait("big")
    log, older = runs.files("big", ".log"), runs.files("big", ".log.1")
    assert older.exists()
    assert log.stat().st_size + older.stat().st_size <= 8192 + 200
    assert (mode(log), mode(older)) == (0o600, 0o600)
    assert log.read_text().startswith("[mux-job: earlier output is in big.log.1; older output was dropped]\n")
    tail = runs.cli("log", "big", "--lines", "2")
    assert [line.split()[1] for line in tail.stdout.splitlines()] == ["398", "399"]
    assert "RESULT: done" in runs.files("big", ".result").read_text()


def test_tails_reach_into_the_rotated_log(runs: Runs) -> None:
    # Rotated just before the end, the log holds the marker and two lines.
    script = """\
import os
import sys
import time

os.write(1, b''.join(b'line %03d %030d\\n' % (i, 0) for i in range(100)))
deadline = time.monotonic() + 10
while time.monotonic() < deadline:
    try:
        if b'line 099 ' in open(sys.argv[1], 'rb').read():
            break
    except FileNotFoundError:
        pass
    time.sleep(0.01)
else:
    raise SystemExit(3)
os.write(1, b'tail %055d\\n' % 1 + b'tail %055d\\n' % 2)
"""
    runs.run_job("rot", sys.executable, "-c", script, str(runs.files("rot", ".log")), MUX_JOB_LOG_MAX_BYTES="8192")
    runs.wait("rot")
    log = runs.files("rot", ".log").read_text().splitlines()
    assert len(log) == 3, log
    assert log[0].startswith("[mux-job: earlier output is in rot.log.1")
    result = runs.files("rot", ".result").read_text()
    assert "last 20 lines of output:\n  line 083 " in result
    assert "  line 099 " in result
    tail = runs.cli("log", "rot", "--lines", "5").stdout.splitlines()
    assert [line.split()[:2] for line in tail[:2]] == [["line", "098"], ["line", "099"]]
    assert len(tail) == 5
    assert len(runs.cli("log", "rot", "--lines", "0").stdout.splitlines()) == 103


def test_a_missing_program_fails_with_127(runs: Runs) -> None:
    runs.run_job("ghost", "no-such-program-xyz")
    assert "RESULT: BLOCKED exit 127" in runs.wait("ghost")
    assert "cannot run no-such-program-xyz" in runs.files("ghost", ".log").read_text()


def test_names_and_usage(runs: Runs) -> None:
    assert runs.cli("run", "Bad_Name", "--", "true").returncode == 2
    assert runs.cli("run", "ok").returncode == 2
    assert runs.cli("status", "nope").returncode == 1
    assert runs.cli("log", "nope").returncode == 1
    outside = runs.cli("run", "x", "--", "true", FAKE_PANE_ID="")
    assert outside.returncode == 1 and "pass --workspace" in outside.stderr
    explicit = runs.cli("run", "x", "--cwd", str(runs.cwd), "--workspace", "work", "--", "true", FAKE_PANE_ID="")
    assert explicit.returncode == 0, explicit.stderr
    assert runs.record("x")["workspace_id"] == "ws1"  # a label: its ID
    assert "owner_pane" not in runs.record("x")  # outside a pane: no owner pane
    runs.wait("x")


def test_a_job_in_another_workspace_is_read_and_stopped_from_the_callers(runs: Runs) -> None:
    runs.run_job("cross", "sh", "-c", "echo hello-cross-job", extra=("--workspace", "other", "--keep-open"))
    runs.wait("cross")
    record = runs.record("cross")
    pane = record["pane_id"]
    assert record["workspace_id"] == "ws2"
    runs.wait_for(lambda: "fake shell idle" in runs.output(pane), what="the login shell")
    rows = json.loads(runs.cli("status", "cross", "--json").stdout)["jobs"]
    assert rows[0]["window_open"] is True
    assert "hello-cross-job" in runs.output(pane)
    runs.run_job("crossrun", "sleep", "600", extra=("--workspace", "other"))
    other = runs.record("crossrun")["pane_id"]
    runs.started("crossrun")
    stopped = runs.cli("stop", "crossrun")
    assert stopped.returncode == 0, stopped.stdout + stopped.stderr
    assert not runs.is_open(other)
    cleaned = runs.cli("clean", "cross")
    assert cleaned.stdout.startswith("cross: done; pane closed; removed")
    assert not runs.is_open(pane)


def test_the_runner_of_a_moved_pane_closes_it_where_it_is(runs: Runs) -> None:
    # The pane moved (a new ID) while the job ran: the runner's own ID is gone, its close follows the pane by label.
    gate = runs.home / "gate"
    runs.run_job("roam", "sh", "-c", f"until [ -e {shlex.quote(str(gate))} ]; do sleep 0.05; done")
    old = runs.record("roam")["pane_id"]
    runs.started("roam")
    moved = runs.provider.move(old)
    gate.touch()
    assert "RESULT: done" in runs.wait("roam")
    runs.wait_for(lambda: not runs.is_open(moved), what="the moved pane to close itself")
    assert [call[1] for call in runs.calls("close_pane")] == [moved]


def test_a_pane_that_is_no_longer_the_jobs_is_never_closed(runs: Runs) -> None:
    # The job's recorded pane ID now names another pane (another label: an ID reused after a restart): clean, a new
    # run and stop never close it.
    runs.run_job("build", "false", extra=("--keep-open",))
    pane = runs.record("build")["pane_id"]
    runs.wait("build")
    runs.wait_for(lambda: "fake shell idle" in runs.output(pane), what="the login shell")
    with runs.provider.synced():
        runs.provider.table[pane].label = "user-editor"
    assert runs.cli("status", "build").stdout.split("\t")[3] == "pane closed"
    cleaned = runs.cli("clean", "build")
    assert cleaned.returncode == 0, cleaned.stdout + cleaned.stderr
    assert cleaned.stdout == "build: failed; no pane; removed build.log, build.result, build.json\n"
    assert runs.is_open(pane) and runs.calls("close_pane") == []
    runs.run_job("api", "false", extra=("--keep-open",))
    api = runs.record("api")["pane_id"]
    runs.wait("api")
    runs.wait_for(lambda: "fake shell idle" in runs.output(api), what="the login shell")
    with runs.provider.synced():
        runs.provider.table[api].label = "user-editor"
    replaced = runs.run_job("api", "true")
    assert "closed the pane of its previous run" not in replaced.stdout
    assert runs.is_open(api) and api not in [call[1] for call in runs.calls("close_pane")]
    runs.wait("api")


# ownership ---------------------------------------------------------------------------------------------------

def test_the_owner_is_recorded_and_shown_tagged(runs: Runs) -> None:
    lane = runs.open_lane("lane-a")
    runs.run_job("inlane", "true", LOOMATIC_LANE="lane-a", LOOMATIC_LANE_GENERATION="g1")
    runs.run_job("mine", "true")
    runs.run_job("orphan", "true", FAKE_PANE_ID="ws1:p99-gone", **{"LOOMATIC_LANE": ""})
    for name in ("inlane", "mine", "orphan"):
        runs.wait(name)
    record = runs.record("inlane")
    assert (record["owner_lane"], record["owner_generation"], record["owner_pane"]) == ("lane-a", "g1", runs.caller)
    mine = runs.record("mine")
    assert (mine["owner_pane"], "owner_lane" in mine, "owner_generation" in mine) == (runs.caller, False, False)
    # A generation without a lane is not recorded.
    runs.run_job("stray-gen", "true", LOOMATIC_LANE_GENERATION="g9")
    assert "owner_generation" not in runs.record("stray-gen")
    runs.wait("stray-gen")
    # An old record has no owner fields: shown as -.
    runs.fabricate("old", "done", 60)

    def owners() -> dict[str, str]:
        rows = runs.cli("status").stdout.splitlines()
        return {row.split("\t")[0]: row.split("\t")[4] for row in rows}

    assert owners() == {"inlane": "owner lane-a", "mine": f"owner {runs.caller}", "old": "owner -",
                        "orphan": "owner ws1:p99-gone (pane gone)", "stray-gen": f"owner {runs.caller}"}
    rows = {row["name"]: row for row in json.loads(runs.cli("status", "--json").stdout)["jobs"]}
    assert {key: rows["inlane"][key] for key in ("owner", "owner_state", "owner_lane", "owner_generation",
                                                 "owner_pane")} == {
        "owner": "lane-a", "owner_state": "live", "owner_lane": "lane-a", "owner_generation": "g1",
        "owner_pane": runs.caller}
    assert (rows["old"]["owner"], rows["old"]["owner_state"], rows["old"]["owner_lane"]) == ("-", None, None)
    assert rows["orphan"]["owner_state"] == "pane gone"
    # One check per owner pane, however many jobs it owns.
    before = len([call for call in runs.calls("pane_alive") if call[1] == runs.caller])
    runs.cli("status")
    assert len([call for call in runs.calls("pane_alive") if call[1] == runs.caller]) - before == 1
    # The lane released here (its record gone): closed. A new start record (a new generation) opens it again.
    lane.unlink()
    assert owners()["inlane"] == "owner lane-a (closed)"
    runs.open_lane("lane-a", generation="g2", suffix=".lane")  # resumed: a new generation, still that lane
    assert owners()["inlane"] == "owner lane-a"


def test_a_bare_clean_inside_a_lane_touches_only_its_own_jobs(runs: Runs) -> None:
    runs.monkeypatch.setenv("MUX_JOB_AUTO_PRUNE", "0")
    runs.open_lane("lane-a")
    runs.open_lane("lane-b")
    runs.run_job("job-a", "sh", "-c", "exit 2", LOOMATIC_LANE="lane-a")
    runs.run_job("job-b", "sh", "-c", "exit 2", LOOMATIC_LANE="lane-b")
    runs.run_job("job-c", "true")
    for name in ("job-a", "job-b", "job-c"):
        runs.wait(name)
    runs.fabricate("job-old", "failed", 60)
    in_lane = runs.cli("clean", LOOMATIC_LANE="lane-a")
    assert in_lane.returncode == 0, in_lane.stderr
    assert in_lane.stdout.splitlines() == [
        "job-a: failed; no pane; removed job-a.log, job-a.result, job-a.json",
        "left 3 jobs of other owners alone (inside lane lane-a a bare clean touches only its own; mux-job status "
        "lists them)"]
    assert runs.names() == ["job-b", "job-c", "job-old"]
    # Another lane with no job of its own: nothing removed. A named clean is explicit and goes anywhere.
    assert runs.cli("clean", LOOMATIC_LANE="lane-z").stdout.splitlines()[-1][:21] == "left 3 jobs of other "
    assert runs.names() == ["job-b", "job-c", "job-old"]
    named = runs.cli("clean", "job-old", LOOMATIC_LANE="lane-a")
    assert named.stdout == "job-old: failed; no pane; removed job-old.log, job-old.json\n"
    # The coordinator (no lane) keeps today's bare clean: every finished job.
    everything = runs.cli("clean")
    assert [line.split(":")[0] for line in everything.stdout.splitlines()] == ["job-b", "job-c"]
    assert runs.names() == []


def test_run_refuses_to_replace_another_live_lanes_job_and_allows_its_owner(runs: Runs) -> None:
    lane_b = runs.open_lane("lane-b")
    runs.run_job("shared", "sh", "-c", "echo evidence; exit 4", LOOMATIC_LANE="lane-b", LOOMATIC_LANE_GENERATION="g1")
    runs.wait("shared")
    runs.fabricate("shared-2", "done", 60)  # taken: the suggestion skips it
    for env in ({"LOOMATIC_LANE": "lane-a"}, {}):  # another lane, and the coordinator
        refused = runs.cli("run", "shared", "--cwd", str(runs.cwd), "--", "true", **env)
        assert refused.returncode == 1, refused.stdout
        assert ("mux-job run: shared is a finished job (failed) of lane lane-b, which is still open: its log and "
                "result are that lane's evidence, so this run does not replace them. Use a different name, for "
                "example shared-3") in refused.stderr
        assert "evidence" in runs.files("shared", ".log").read_text()
        assert runs.record("shared")["owner_lane"] == "lane-b"
    assert len(runs.calls("open_pane")) == 1
    # Its owner re-runs it, also after a resume (a new generation).
    again = runs.run_job("shared", "true", LOOMATIC_LANE="lane-b", LOOMATIC_LANE_GENERATION="g2")
    assert "started job shared" in again.stdout
    runs.wait("shared")
    assert runs.record("shared")["owner_generation"] == "g2"
    # Once lane-b is no longer open here its jobs are anyone's to replace.
    lane_b.unlink()
    runs.run_job("shared", "true", LOOMATIC_LANE="lane-a")
    runs.wait("shared")
    # The coordinator re-runs a name it owns; a lane may replace the coordinator's finished job (no owner lane).
    for env in ({}, {}, {"LOOMATIC_LANE": "lane-a"}):
        runs.run_job("coord", "true", **env)
        runs.wait("coord")
    # An old record without owner fields is never guarded.
    runs.fabricate("legacy", "failed", 60)
    runs.run_job("legacy", "true", LOOMATIC_LANE="lane-a")
    runs.wait("legacy")


def test_a_former_lane_variable_owns_nothing(runs: Runs) -> None:
    """After the rename the owner lane is LOOMATIC_LANE; a job started with only a former DOTFILES_LANE (a lane
    started before the rename) is the unnamed lane's, which owns no live lane's jobs, and a former name beside
    LOOMATIC_LANE changes nothing. Mutation caught: reading the owner from the former variable again (it could
    then replace or clean another live lane's evidence)."""
    runs.monkeypatch.setenv("MUX_JOB_AUTO_PRUNE", "0")
    runs.open_lane("lane-a")
    runs.open_lane("lane-b")
    runs.run_job("beside", "true", LOOMATIC_LANE="lane-a", DOTFILES_LANE="lane-b", LOOMATIC_LANE_GENERATION="g1")
    runs.run_job("former", "true", DOTFILES_LANE="lane-b", DOTFILES_LANE_GENERATION="g1")
    runs.run_job("job-b", "sh", "-c", "echo evidence; exit 4", LOOMATIC_LANE="lane-b")
    for name in ("beside", "former", "job-b"):
        runs.wait(name)
    assert (runs.record("beside")["owner_lane"], runs.record("beside")["owner_generation"]) == ("lane-a", "g1")
    assert runs.record("former")["owner_lane"] == "(unnamed)"
    assert "owner_generation" not in runs.record("former")
    for names in ({"DOTFILES_LANE": "lane-b"}, {"LOOMATIC_LANE": "lane-a", "DOTFILES_LANE": "lane-b"}):
        refused = runs.cli("run", "job-b", "--cwd", str(runs.cwd), "--", "true", **names)
        assert refused.returncode == 1, refused.stdout
        assert "of lane lane-b, which is still open" in refused.stderr
        cleaned = runs.cli("clean", **names)
        assert "job-b:" not in cleaned.stdout
        assert "job-b" in runs.names()
    # Its owner re-runs it.
    runs.run_job("job-b", "true", LOOMATIC_LANE="lane-b")
    runs.wait("job-b")


def test_a_lane_job_runs_with_the_lane_markers_in_a_fresh_shell(runs: Runs) -> None:
    """fable-b #4: a job started from a lane runs with the lane's markers even when the job's pane starts as a fresh
    shell without the caller's lane variables (#167: no exec-time guard any more)."""
    runs.monkeypatch.setenv("FAKE_FRESH_SHELL", "1")
    probe = ("import json, os, sys; "
             "open(sys.argv[1], 'w').write(json.dumps({"
             "'lane': os.environ.get('LOOMATIC_LANE'), "
             "'service': os.environ.get('LOOMATIC_LANE_SERVICE'), "
             "'shims': os.environ.get('LOOMATIC_LANE_SHIMS')"
             "}))")
    lane_out = runs.home / "lane-env.json"
    runs.run_job("marked", sys.executable, "-c", probe, str(lane_out), LOOMATIC_LANE="lane-a")
    runs.wait("marked")
    seen = json.loads(lane_out.read_text())
    assert (seen["lane"], seen["service"], seen["shims"]) == ("lane-a", "1", None), seen
    # A coordinator's job carries no lane.
    coord_out = runs.home / "coord-env.json"
    runs.run_job("coord", sys.executable, "-c", probe, str(coord_out))
    runs.wait("coord")
    assert json.loads(coord_out.read_text())["lane"] is None


# expiry ------------------------------------------------------------------------------------------------------

def test_prune_by_age_with_the_never_cases(runs: Runs, monkeypatch: pytest.MonkeyPatch) -> None:
    day = 24 * HOUR
    runs.fabricate("done-old", "done", 25 * HOUR)
    runs.fabricate("done-new", "done", 23 * HOUR)
    runs.fabricate("failed-old", "failed", 8 * day)
    runs.fabricate("failed-new", "failed", 6 * day)
    runs.fabricate("stopped-old", "stopped", 8 * day, exit_code=143)
    dead = subprocess.Popen(["true"])
    dead.wait()
    # A runner that died without recording an end (gone), started long ago.
    runs.fabricate("gone-old", "running", 8 * day, runner_pid=dead.pid, ended_at=None)
    runs.fabricate("running-old", "running", 30 * day, runner_pid=os.getpid(), ended_at=None)
    kept = runs.provider.add_pane("job-keep-old")
    runs.fabricate("keep-old", "done", 30 * day, keep_open=True, pane_id=kept)
    left = runs.provider.add_pane("job-left-open")
    runs.fabricate("left-open", "failed", 8 * day, pane_id=left)
    listing = runs.cli("prune", "--dry-run")
    assert listing.returncode == 0, listing.stderr
    lines = listing.stdout.splitlines()
    assert [line.split(":")[0] for line in lines] == ["done-old", "failed-old", "gone-old", "left-open", "stopped-old"]
    assert re.match(r"^done-old: done, ended 1\.0 d ago \(expired\); would remove$", lines[0])
    assert lines[3].endswith("(expired); would remove and close its pane"), lines[3]
    assert len(runs.names()) == 9
    assert runs.calls("close_pane") == []
    done = runs.cli("prune")
    assert done.returncode == 0, done.stderr
    assert "done-old: done, ended 1.0 d ago (expired); removed done-old.log, done-old.json" in done.stdout
    assert runs.names() == ["done-new", "failed-new", "keep-old", "running-old"]
    assert runs.is_open(kept)
    assert [call[1] for call in runs.calls("close_pane")] == [left]
    assert runs.cli("prune").stdout.startswith("nothing to prune (done jobs go after 24 h, failed, stopped or gone "
                                               "ones after 7 days, the oldest finished past 100 jobs or 1024 MiB)")
    # A pane it cannot check is never pruned (the provider fails).
    unsure = runs.provider.add_pane("job-unsure")
    runs.fabricate("unsure", "done", 30 * day, pane_id=unsure)

    def fails(ids: Any, label: str) -> None:
        raise core.job_error("fake: cannot tell", None)

    monkeypatch.setattr(runs.provider, "locate", fails)
    runs.cli("prune")
    assert "unsure" in runs.names()


def test_prune_caps_count_and_size_done_first(runs: Runs) -> None:
    runs.fabricate("failed-oldest", "failed", 5 * HOUR, log_bytes=100)
    runs.fabricate("failed-old", "failed", 4 * HOUR, log_bytes=100)
    runs.fabricate("done-old", "done", 3 * HOUR, log_bytes=100)
    runs.fabricate("done-new", "done", 2 * HOUR, log_bytes=100)
    runs.fabricate("running", "running", 9 * HOUR, runner_pid=os.getpid(), ended_at=None, log_bytes=100)
    capped = runs.cli("prune", "--dry-run", MUX_JOB_PRUNE_MAX_JOBS="3")
    assert [line.split(":")[0] for line in capped.stdout.splitlines()] == ["done-old", "done-new"]
    assert "(over the cap); would remove" in capped.stdout
    assert [line.split(":")[0] for line in runs.cli("prune", "--dry-run", MUX_JOB_PRUNE_MAX_JOBS="2").stdout
            .splitlines()] == ["done-old", "done-new", "failed-oldest"]
    # By size: one byte allows nothing finished to stay; the running job stays whatever the cap.
    sized = runs.cli("prune", MUX_JOB_PRUNE_MAX_BYTES="1")
    assert [line.split(":")[0] for line in sized.stdout.splitlines()] == [
        "done-old", "done-new", "failed-oldest", "failed-old"]
    assert runs.names() == ["running"]


def test_the_automatic_prune_is_throttled_and_can_be_turned_off(runs: Runs) -> None:
    stamp = runs.dir / ".pruned"
    runs.fabricate("expired", "done", 48 * HOUR)
    # Never on status, log or wait.
    runs.cli("status")
    runs.cli("log", "expired")
    assert runs.names() == ["expired"]
    assert not stamp.exists()
    # MUX_JOB_AUTO_PRUNE=0: run and clean leave it.
    runs.run_job("first", "true", MUX_JOB_AUTO_PRUNE="0")
    runs.wait("first")
    runs.cli("clean", "first", MUX_JOB_AUTO_PRUNE="0")
    runs.cli("clean", "nope", MUX_JOB_AUTO_PRUNE="0")  # a named clean of no job either
    assert runs.names() == ["expired"]
    assert not stamp.exists()
    # The first run prunes and stamps; it says so on stderr.
    started = runs.run_job("second", "true")
    assert "mux-job: pruned 1 expired job (expired; mux-job prune --dry-run shows what is next)" in started.stderr
    assert runs.names() == ["second"]
    assert stamp.exists()
    runs.wait("second")
    # Within the hour clean does not prune again.
    runs.fabricate("expired", "done", 48 * HOUR)
    cleaned = runs.cli("clean", "second")
    assert cleaned.stderr == ""
    assert runs.names() == ["expired"]
    # An hour later it does.
    old = time.time() - 2 * HOUR
    os.utime(stamp, (old, old))
    cleaned = runs.cli("clean")
    assert "mux-job: pruned 1 expired job" in cleaned.stderr
    assert runs.names() == []
    assert stamp.stat().st_mtime > time.time() - 60
