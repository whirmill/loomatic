"""The wait process: pid files, replacement, detaching and waking the coordinator."""
from __future__ import annotations

import contextlib
import json
import os
import re
import signal
import subprocess
import time
from pathlib import Path

import mux_shared

# At module level, not in the functions: stopped_message runs in a wait's stop handler.
from .api import mux_label, notify_failure
from .backend import current_name
from .config import CODEX_QUEUE_TIMEOUT_S, REPLACED_EXIT
from .state import log, rearm_command, state_path, write_json


def codex_queue_timeout() -> float:
    """Bound (seconds) for `codex queue` (LANE_CODEX_QUEUE_TIMEOUT_S, alias HERDR_LANE_..., default 30)."""
    raw = mux_shared.lane_env("CODEX_QUEUE_TIMEOUT_S")
    return float(raw) if raw else CODEX_QUEUE_TIMEOUT_S


def wake(lane: str, thread: str, message: str, path: Path, title: str = " needs its coordinator") -> bool:
    """Queue the message on the Codex thread (bounded by CODEX_QUEUE_TIMEOUT_S): True when queued;
    on error or timeout falls back to a multiplexer notification and returns False (recorded as
    ended not_delivered, still owed)."""
    timeout = codex_queue_timeout()
    try:
        result = subprocess.run(["codex", "queue", "--thread", thread, "--message", message],
                                capture_output=True, text=True, timeout=timeout)
        log(path, f"codex queue exit {result.returncode}: {(result.stdout + result.stderr).strip()}")
        if result.returncode == 0:
            return True
    except subprocess.TimeoutExpired:
        log(path, f"codex queue timed out after {timeout:g} s")
    except OSError as error:
        log(path, f"codex queue failed: {error}")
    try:
        failed = notify_failure(f"Lane {lane}{title}", message, timeout=30)
        log(path, f"fell back to a {mux_label()} notification" if failed is None
            else f"{mux_label()} notification not shown: {failed}")
    except (OSError, subprocess.SubprocessError) as error:
        log(path, f"{mux_label()} notification failed: {error}")
    return False


def waits_on(command: str, lane: str) -> bool:
    """Whether a process command line is a herdr-lane (or `lane`) wait on this lane: `send|wait <lane>` or
    `watch ... <lane> ...` here, `remote watch ... --lane <lane>` or `remote lanes ... --lane a,<lane>,b`
    (a coordinator's watch) on a lane's machine. A reused pid of anything else is not."""
    return bool(re.search(rf"(?:herdr-lane|\blane)\b.*\s(?:send|wait|--lane)\s+{re.escape(lane)}(?:\s|$)", command)
                or re.search(rf"(?:herdr-lane|\blane)\b.*\swatch\s(?:.*\s)?{re.escape(lane)}(?:\s|$)", command)
                or re.search(rf"herdr-lane\b.*\sremote\s+lanes\s.*--lane\s+(?:\S*,)?{re.escape(lane)}(?:[,\s]|$)",
                             command))


def running_wait(pid_path: Path, lane: str | None = None) -> tuple[int, str | None] | None:
    """The wait armed on this lane, if it still runs: (pid, its --until-file).

    A pid file whose process is gone, or is no wait on this lane (a reused pid), is stale and
    removed.
    """
    lane = lane or pid_path.name.rsplit(".", 1)[0]
    try:
        raw = pid_path.read_text()
    except OSError:
        return None
    try:
        record = json.loads(raw)
    except ValueError:
        record = None
    if isinstance(record, int):  # a bare pid, written before until-file records
        record = {"pid": record}
    if not isinstance(record, dict) or not isinstance(record.get("pid"), int):
        return None
    try:
        command = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(record["pid"])],
                                 capture_output=True, text=True, timeout=10).stdout
    except (OSError, subprocess.SubprocessError):
        return None
    if waits_on(command, record.get("lane") or lane):
        return record["pid"], record.get("until_file")
    with contextlib.suppress(OSError):
        if pid_path.read_text() == raw:  # not rewritten meanwhile by a new wait
            pid_path.unlink()
    return None


def running_watch(pid_path: Path, lane: str | None = None) -> dict | None:
    """The live watch armed on this lane, if it still runs: {"pid", "lane", "lanes", "by"}.

    A pid file whose process is gone, or is no watch on this lane (a reused pid), is stale and removed."""
    lane = lane or pid_path.name.rsplit(".", 1)[0]
    try:
        raw = pid_path.read_text()
    except OSError:
        return None
    try:
        record = json.loads(raw)
    except ValueError:
        record = None
    if not isinstance(record, dict) or not isinstance(record.get("pid"), int):
        return None
    target = str(record.get("lane") or lane)
    try:
        command = subprocess.run(["ps", "-ww", "-o", "command=", "-p", str(record["pid"])],
                                 capture_output=True, text=True, timeout=10).stdout
    except (OSError, subprocess.SubprocessError):
        return None
    if waits_on(command, target):
        raw_lanes = record.get("lanes")
        lanes = ([str(item) for item in raw_lanes if isinstance(item, str) and item]
                 if isinstance(raw_lanes, list) else []) or [target]
        owner = record.get("by") if isinstance(record.get("by"), str) and record.get("by") else None
        return {"pid": record["pid"], "lane": target, "lanes": lanes, "by": owner}
    with contextlib.suppress(OSError):
        if pid_path.read_text() == raw:  # not rewritten meanwhile by a new watch
            pid_path.unlink()
    return None


def _pid_exited(pid: int) -> bool:
    """True when `pid` is gone or already a zombie waiting to be reaped."""
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        return False
    try:
        stat_out = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)],
                                  capture_output=True, text=True, timeout=5).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return False
    return not stat_out or stat_out.startswith("Z")


def replace_watch(old_pid: int, old_lanes: list[str], by: str, *, wait_s: float = 5.0) -> int | None:
    """Stop an earlier watch by the same coordinator (its process group), marking `.watch.replaced`, and wait
    briefly for it to finish flushing and exit so only one stream remains and any staged result stays owed."""
    markers = [state_path(lane, ".watch.replaced") for lane in old_lanes]
    for marker in markers:
        with contextlib.suppress(OSError):
            marker.parent.mkdir(parents=True, exist_ok=True)
            write_json(marker, {"pid": old_pid, "by": by})
    try:
        pgid = os.getpgid(old_pid)
        os.kill(old_pid, signal.SIGTERM)  # the watch first: see replace_running
    except OSError:
        for marker in markers:
            marker.unlink(missing_ok=True)
        return None
    if pgid != os.getpgid(0):
        with contextlib.suppress(OSError):
            os.killpg(pgid, signal.SIGTERM)
    deadline = time.monotonic() + max(0.0, wait_s)
    while time.monotonic() < deadline and not _pid_exited(old_pid):
        time.sleep(0.02)
    return old_pid


def watch_replaced_by(lanes: list[str]) -> str | None:
    """If this watch process was replaced by a newer watch, return what replaced it and clean its markers."""
    found: str | None = None
    for lane in lanes:
        marker = state_path(lane, ".watch.replaced")
        try:
            record = json.loads(marker.read_text())
        except (OSError, ValueError):
            continue
        if isinstance(record, dict) and record.get("pid") == os.getpid():
            marker.unlink(missing_ok=True)
            if found is None and record.get("by"):
                found = str(record["by"])
    return found


def replace_running(pid_path: Path, running: tuple[int, str | None] | None, by: str, *,
                    wait_s: float = 0.0) -> int | None:
    """Stop the earlier wait on this lane (its whole process group), telling it what replaced it; with `wait_s`,
    wait that long at most for it to finish flushing and exit, as replace_watch does (`lane suspend`)."""
    if not running:
        return None
    pid = running[0]
    replaced = pid_path.with_suffix(".replaced")
    write_json(replaced, {"pid": pid, "by": by})
    try:
        # A detached wait leads no session of its own: its group is the first
        # child's. A foreground wait leads its own group (see own_group).
        pgid = os.getpgid(pid)
        # The wait itself first, then its group (its herdr and ssh calls): macOS's killpg signals the group's
        # members one at a time, newest first, so a call could die and its death be read before the wait had
        # its own signal. Posted first, the wait's signal runs its stop handler before it can read that death.
        os.kill(pid, signal.SIGTERM)
    except OSError:
        replaced.unlink(missing_ok=True)
        return None
    with contextlib.suppress(OSError):
        os.killpg(pgid, signal.SIGTERM)
    deadline = time.monotonic() + max(0.0, wait_s)
    while time.monotonic() < deadline and not _pid_exited(pid):
        time.sleep(0.02)
    return pid


def stopped_message(lane: str, pid_path: Path, until_file: Path | None) -> str:
    """What a stopped foreground wait prints: never a lane result."""
    replaced = pid_path.with_suffix(".replaced")
    try:
        record = json.loads(replaced.read_text())
    except (OSError, ValueError):
        record = {}
    if isinstance(record, dict) and record.get("pid") == os.getpid():
        replaced.unlink(missing_ok=True)
        return (f"{mux_label()} lane {lane}: replaced by a newer `{record.get('by')}`, which carries on (exit "
                f"{REPLACED_EXIT}: not an event, ignore it).")
    rearm = rearm_command(lane, until_file)
    return f"{mux_label()} lane {lane}: this wait was stopped. Not a lane result: re-arm with {rearm} if the lane still works."


def async_list() -> bool:
    """Whether this runs as `... &` inside a compound command of a non-interactive shell.

    bash, zsh and dash start such an asynchronous list with SIGINT and SIGQUIT ignored (POSIX,
    job control off), and Python keeps an inherited SIG_IGN; a plain command and Claude Code's
    run_in_background keep both at their defaults (checked live, 2026-11-27). Read before any
    handler is installed. LANE_ASYNC_OK=1 (alias HERDR_LANE_ASYNC_OK) skips it for a harness that ignores both
    itself.
    """
    if mux_shared.lane_env("ASYNC_OK") == "1":
        return False
    return signal.getsignal(signal.SIGINT) == signal.SIG_IGN and signal.getsignal(signal.SIGQUIT) == signal.SIG_IGN


def own_group() -> None:
    """Give a foreground wait its own process group, so a replacement stops
    only it and its herdr subprocess, never the caller's shell."""
    with contextlib.suppress(OSError):
        os.setpgid(0, 0)


def detach() -> bool:
    """Return True in the detached grandchild, False in the original process. On Rex the caller's terminal is
    remembered first: the grandchild has no terminal ancestor left for its notices (mux_shared.terminal_notice)."""
    if current_name() == "rex":
        mux_shared.remember_terminal()
    child = os.fork()
    if child:
        os.waitpid(child, 0)
        return False
    os.setsid()
    if os.fork():
        os._exit(0)
    null = os.open(os.devnull, os.O_RDWR)
    for fd in (0, 1, 2):
        os.dup2(null, fd)
    return True
