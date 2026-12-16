#!/usr/bin/env python3
"""The shared foundations in mux_shared (issue #207, stage 9): the state library (state_home, write_private, pid_alive,
the flock-liveness lock_held), the IO helpers (tail_lines, write_fully), the SSH runner (ssh_run), the one
async_list/detach, and the file watcher (FileWatcher), with the tools that adopted them.

The watcher's cases run in every mode the platform has: the stat poll everywhere (Linux's path, as mux-job's wait
has always run there), kqueue where select.kqueue exists (macOS, BSD). Each helper is looked up through `shared()`,
so a tree without it fails by assertion.
"""
from __future__ import annotations

import fcntl
import os
import select
import signal
import stat
import subprocess
import sys
import threading
import time
from collections.abc import Callable
from pathlib import Path
from unittest import mock

import pytest
from gate_python import system_path

import mux_heavy
import mux_shared
from mux_job import core as job_core
from mux_lane import processes

MODES = ["poll", *(["kqueue"] if hasattr(select, "kqueue") and hasattr(select, "KQ_FILTER_VNODE") else [])]
WAKE_BOUND_S = {"kqueue": 0.8, "poll": 1.2}  # well under the 5 s timeout each case gives


def shared(name: str) -> object:
    assert hasattr(mux_shared, name), f"mux_shared has no {name}: the shared foundation is missing"
    return getattr(mux_shared, name)


# The file watcher ---------------------------------------------------------------------------------------------


def watcher(paths: list[Path], mode: str):
    watch = shared("FileWatcher")(paths, poll=mode == "poll")  # type: ignore[operator]
    assert watch.mode == mode
    return watch


def wakes_on(watch, change: Callable[[], None], timeout: float = 5.0) -> tuple[bool | None, float]:
    """(what next() answered, how long it took) for `change` made 0.1 s into the wait, from another thread."""
    def later() -> None:
        time.sleep(0.1)
        change()

    thread = threading.Thread(target=later, daemon=True)
    thread.start()
    began = time.monotonic()
    woke = watch.next(timeout)
    elapsed = time.monotonic() - began
    thread.join(5)
    return woke, elapsed


def settle(watch) -> None:
    """Consume what an earlier change left (kqueue may report one change in more than one batch), so the next case
    wakes on its own change only."""
    for _ in range(20):
        if not watch.next(0.2):
            return
    raise AssertionError("the watcher kept waking with no change")


def replace(path: Path, text: str) -> None:
    scratch = path.with_name(f".{path.name}.scratch")
    scratch.write_text(text)
    os.replace(scratch, path)


def append(path: Path, text: str) -> None:
    with open(path, "a") as handle:
        handle.write(text)


@pytest.mark.parametrize("mode", MODES)
def test_the_watcher_wakes_when_a_missing_file_is_created(tmp_path: Path, mode: str) -> None:
    target = tmp_path / "later.json"
    watch = watcher([target], mode)
    try:
        woke, elapsed = wakes_on(watch, lambda: target.write_text("{}"))
        assert woke is True
        assert elapsed < WAKE_BOUND_S[mode], f"{mode} woke in {elapsed:.3f} s"
    finally:
        watch.close()


@pytest.mark.parametrize("mode", MODES)
def test_the_watcher_wakes_on_an_append_which_its_directory_never_sees(tmp_path: Path, mode: str) -> None:
    target = tmp_path / "job.log"
    target.write_text("first line\n")
    watch = watcher([target], mode)
    try:
        woke, elapsed = wakes_on(watch, lambda: append(target, "second line\n"))
        assert woke is True, "an append to a watched file must wake the watcher (kqueue: the file's own fd)"
        assert elapsed < WAKE_BOUND_S[mode], f"{mode} woke in {elapsed:.3f} s"
    finally:
        watch.close()


@pytest.mark.parametrize("mode", MODES)
def test_the_watcher_wakes_on_an_atomic_replace_and_follows_the_new_file(tmp_path: Path, mode: str) -> None:
    target = tmp_path / "record.json"
    target.write_text('{"state": "running"}\n')
    watch = watcher([target], mode)
    try:
        woke, elapsed = wakes_on(watch, lambda: replace(target, '{"state": "done"}\n'))
        assert woke is True
        assert elapsed < WAKE_BOUND_S[mode], f"{mode} woke in {elapsed:.3f} s"
        # The replacement is the file watched now: an append to it (no directory event) wakes too.
        settle(watch)
        woke, elapsed = wakes_on(watch, lambda: append(target, "more\n"))
        assert woke is True, "an append to the file that replaced the target must wake the watcher"
        assert elapsed < WAKE_BOUND_S[mode], f"{mode} woke in {elapsed:.3f} s"
    finally:
        watch.close()


@pytest.mark.parametrize("mode", MODES)
def test_the_watcher_watches_paths_across_several_directories(tmp_path: Path, mode: str) -> None:
    first, second, third = (tmp_path / name for name in ("a", "b", "c"))
    for directory in (first, second, third):
        directory.mkdir()
    existing = first / "one.json"
    existing.write_text("{}")
    missing = second / "two.json"
    appended = third / "three.log"
    appended.write_text("")
    watch = watcher([existing, missing, appended], mode)
    try:
        for label, change in (("create in b", lambda: missing.write_text("{}")),
                              ("replace in a", lambda: replace(existing, '{"v": 2}')),
                              ("append in c", lambda: append(appended, "line\n"))):
            settle(watch)
            woke, elapsed = wakes_on(watch, change)
            assert woke is True, label
            assert elapsed < WAKE_BOUND_S[mode], f"{label}: {mode} woke in {elapsed:.3f} s"
        # Another file in a watched directory is no change of a target.
        settle(watch)
        woke, _ = wakes_on(watch, lambda: (first / "other.json").write_text("{}"), timeout=0.6)
        assert woke is False, "a file the watcher does not name must not wake it"
    finally:
        watch.close()


@pytest.mark.parametrize("mode", MODES)
def test_the_watcher_times_out_without_a_change_and_answers_none_once_closed(tmp_path: Path, mode: str) -> None:
    target = tmp_path / "quiet.json"
    target.write_text("{}")
    watch = watcher([target], mode)
    began = time.monotonic()
    assert watch.next(0.3) is False
    assert time.monotonic() - began >= 0.25
    watch.close()
    assert watch.next(0.1) is None


def test_mux_job_waits_through_the_shared_watcher(tmp_path: Path) -> None:
    """mux-job's StateFileWatcher is an adapter: its records, in the shared watcher's mode."""
    shared("FileWatcher")
    watch = job_core.StateFileWatcher(tmp_path, ["one", "two"], force_poll=True)
    try:
        assert isinstance(watch._watch, mux_shared.FileWatcher)
        assert watch._watch.paths == [tmp_path / "one.json", tmp_path / "two.json"]
        assert watch.mode == "poll"
    finally:
        watch.close()


# The state library ------------------------------------------------------------------------------------------


def test_state_home_is_xdg_state_home_else_home_local_state(tmp_path: Path) -> None:
    state_home = shared("state_home")
    assert state_home({"XDG_STATE_HOME": str(tmp_path / "s"), "HOME": str(tmp_path)}) == tmp_path / "s"
    assert state_home({"XDG_STATE_HOME": "", "HOME": str(tmp_path)}) == tmp_path / ".local/state"
    assert mux_shared.lane_state_dir({"HOME": str(tmp_path)}) == tmp_path / ".local/state/lane"


def test_write_private_replaces_atomically_readable_by_this_user_only(tmp_path: Path) -> None:
    write_private = shared("write_private")
    path = tmp_path / "x.session"
    path.write_text("old")
    path.chmod(0o644)
    write_private(path, '{"v": 1}')  # type: ignore[operator]
    assert path.read_text() == '{"v": 1}'
    assert stat.S_IMODE(path.stat().st_mode) == 0o600
    assert [entry.name for entry in tmp_path.iterdir()] == ["x.session"], "no temporary file is left"
    mux_shared.replace_file(path, "shared")
    assert stat.S_IMODE(path.stat().st_mode) == 0o644, "a plain record keeps 0644"


def test_pid_alive_is_one_strict_copy_for_job_and_heavy() -> None:
    pid_alive = shared("pid_alive")
    assert pid_alive(os.getpid()) is True  # type: ignore[operator]
    for value in (True, 0, -1, "1", None, 10**30):
        assert pid_alive(value) is False, value  # type: ignore[operator]
    assert mux_heavy.alive is mux_shared.pid_alive and job_core.pid_alive is mux_shared.pid_alive
    child = subprocess.Popen([sys.executable, "-c", "pass"])
    child.wait()
    assert pid_alive(child.pid) is False  # type: ignore[operator]


def test_mux_job_takes_a_bool_or_an_out_of_range_pid_for_no_process() -> None:
    """mux-job's runner check now is lane-heavy's strict one: a record's `true` is no pid 1, and a pid beyond the C
    int range (a corrupt record) is no process rather than an OverflowError out of status or wait."""
    assert job_core.pid_alive(True) is False
    assert job_core.pid_alive(10**30) is False


def test_lock_held_is_the_liveness_of_the_flock_holder(tmp_path: Path) -> None:
    lock_held = shared("lock_held")
    ticket = tmp_path / "ticket.json"
    assert lock_held(ticket) is False, "a missing file is held by nobody"  # type: ignore[operator]
    ticket.write_text("{}")
    assert lock_held(ticket) is False  # type: ignore[operator]
    holder = subprocess.Popen(
        [sys.executable, "-c", "import fcntl, os, sys, time; fd = os.open(sys.argv[1], os.O_RDONLY); "
         "fcntl.flock(fd, fcntl.LOCK_EX); print('held', flush=True); time.sleep(60)", str(ticket)],
        stdout=subprocess.PIPE, text=True)
    try:
        assert holder.stdout is not None and holder.stdout.readline().strip() == "held"
        assert lock_held(ticket) is True  # type: ignore[operator]
        holder.send_signal(signal.SIGKILL)  # the kernel drops a dead holder's flock, even by SIGKILL
        holder.wait(10)
        assert lock_held(ticket) is False  # type: ignore[operator]
    finally:
        if holder.poll() is None:
            holder.kill()
            holder.wait(10)
        if holder.stdout is not None:
            holder.stdout.close()
    # The probe never leaves a lock taken behind it.
    fd = os.open(ticket, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    finally:
        os.close(fd)


LANE_SESSION = Path(__file__).resolve().parents[2] / "lib/lane_session.py"


def test_the_lane_session_hook_records_its_lane_through_the_shared_state_library(tmp_path: Path) -> None:
    """lane_session.py reads the lane's record and writes <lane>.session (0600, atomic) with mux_shared's state
    library: only for the lane's own generation and harness kind."""
    lanes = tmp_path / "state/lane"
    lanes.mkdir(parents=True)
    (lanes / "demo.lane").write_text('{"generation": "g1", "kind": "codex", "pane_id": "block:1"}')
    env = {"HOME": str(tmp_path), "PATH": system_path(), "XDG_STATE_HOME": str(tmp_path / "state"),
           "LOOMATIC_LANE": "demo"}

    def hook(generation: str, session: str) -> subprocess.CompletedProcess[str]:
        payload = f'{{"hook_event_name": "SessionStart", "session_id": "{session}", "cwd": "/work"}}'
        return subprocess.run([sys.executable, "-B", str(LANE_SESSION), "codex"], input=payload, text=True,
                              capture_output=True, timeout=30, env={**env, "LOOMATIC_LANE_GENERATION": generation})

    assert hook("g0", "stale").returncode == 0
    assert not (lanes / "demo.session").exists(), "another generation's harness records nothing"
    done = hook("g1", "sess-1")
    assert done.returncode == 0, done.stderr
    written = mux_shared.read_json(lanes / "demo.session")
    assert written is not None
    assert (written["session"], written["generation"], written["pane_id"], written["cwd"]) == ("sess-1", "g1",
                                                                                              "block:1", "/work")
    assert stat.S_IMODE((lanes / "demo.session").stat().st_mode) == 0o600
    assert sorted(entry.name for entry in lanes.iterdir()) == ["demo.lane", "demo.session"]


# IO helpers ---------------------------------------------------------------------------------------------------


def test_tail_lines_reads_the_last_lines_across_a_block_boundary(tmp_path: Path) -> None:
    tail_lines = shared("tail_lines")
    path = tmp_path / "job.log"
    lines = [f"line {number} " + "x" * 200 for number in range(1000)]  # about 200 KiB: several 64 KiB blocks
    path.write_text("\n".join(lines) + "\n")
    assert tail_lines(path, 3) == lines[-3:]  # type: ignore[operator]
    assert tail_lines(path, 0) == lines  # type: ignore[operator]
    assert tail_lines(tmp_path / "missing.log", 5) == []  # type: ignore[operator]
    assert job_core.tail_lines is mux_shared.tail_lines


def test_write_fully_writes_all_of_a_large_payload_to_a_pipe() -> None:
    write_fully = shared("write_fully")
    reader, writer = os.pipe()
    payload = os.urandom(1 << 20)  # past a pipe's buffer: os.write takes it in parts
    received = bytearray()

    def drain() -> None:
        while chunk := os.read(reader, 65536):
            received.extend(chunk)

    thread = threading.Thread(target=drain, daemon=True)
    thread.start()
    try:
        write_fully(writer, payload)  # type: ignore[operator]
    finally:
        os.close(writer)
    thread.join(10)
    os.close(reader)
    assert bytes(received) == payload


# The SSH runner -----------------------------------------------------------------------------------------------


def fake_ssh(directory: Path, body: str) -> dict[str, str]:
    directory.mkdir(parents=True, exist_ok=True)
    ssh = directory / "ssh"
    ssh.write_text("#!/bin/sh\n" + body)
    ssh.chmod(0o755)
    return {"PATH": system_path(directory)}


def test_ssh_run_returns_the_call_and_names_the_machine_when_it_cannot_run(tmp_path: Path) -> None:
    ssh_run, ssh_error = shared("ssh_run"), shared("SshError")
    with mock.patch.dict(os.environ, fake_ssh(tmp_path / "bin", 'for last; do :; done\necho "ran: $last"\nexit 3\n')):
        done = ssh_run("me@box", ["true"], label="box", capture_output=True, text=True)  # type: ignore[operator]
    assert done.returncode == 3, "any exit is the caller's (255: SSH's own failure)"
    assert "ran: zsh -lc true" in done.stdout
    with mock.patch.dict(os.environ, fake_ssh(tmp_path / "slow", "exec sleep 30\n")):
        with pytest.raises(ssh_error, match=r"ssh to box did not finish within 0\.5 s"):  # type: ignore[arg-type]
            ssh_run("me@box", ["true"], label="box", timeout=0.5)  # type: ignore[operator]
    with mock.patch.dict(os.environ, {"PATH": str(tmp_path / "empty")}):
        with pytest.raises(ssh_error, match=r"ssh to me@box failed"):  # type: ignore[arg-type]
            ssh_run("me@box", ["true"])  # type: ignore[operator]


def test_ssh_run_names_a_machine_without_zsh(tmp_path: Path) -> None:
    ssh_run, ssh_error = shared("ssh_run"), shared("SshError")
    # The login-zsh call fails 127; the `sh -c 'command -v zsh'` probe finds none (exit 1, nothing printed).
    body = 'for last; do :; done\ncase "$last" in "zsh -lc"*) exit 127 ;; *) exit 1 ;; esac\n'
    with mock.patch.dict(os.environ, fake_ssh(tmp_path / "bin", body)):
        with pytest.raises(ssh_error, match="zsh is not installed on box"):  # type: ignore[arg-type]
            ssh_run("me@box", ["lane", "status"], label="box")  # type: ignore[operator]
        assert ssh_run("me@box", ["/bin/true"], label="box", login=False).returncode == 1  # type: ignore[operator]


# The asynchronous-list check and the detach ---------------------------------------------------------------------


def test_one_async_list_and_detach_for_lane_and_mux_job() -> None:
    async_list, detach = shared("async_list"), shared("detach")
    assert processes.async_list is async_list and job_core.async_list is async_list
    assert job_core.detach is detach


@pytest.mark.parametrize("remember", [True, False])
def test_detach_remembers_the_terminal_before_it_forks_only_when_asked(remember: bool) -> None:
    detach = shared("detach")
    order: list[str] = []

    class Forked(Exception):
        pass

    def fork() -> int:
        order.append("fork")
        raise Forked

    with mock.patch.object(mux_shared, "remember_terminal", side_effect=lambda: order.append("remember")), \
         mock.patch.object(mux_shared.os, "fork", side_effect=fork), pytest.raises(Forked):
        detach(remember=remember)  # type: ignore[operator]
    assert order == (["remember", "fork"] if remember else ["fork"])
