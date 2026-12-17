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
from .assignments import WATCH_PREFIX, lane_meta, wait_markers
from .config import CODEX_QUEUE_TIMEOUT_S, LANE_NAME, REPLACED_EXIT
from .state import log, rearm_command, state_path, write_json


# What a Codex wake came to (wake): the thread has the outcome; a notification told the user instead; or neither.
QUEUED, NOTIFIED, MISSED = "queued", "notified", "missed"


def wake(lane: str, thread: str, message: str, path: Path, title: str = " needs its coordinator") -> str:
    """Queue the message on the Codex thread (`codex queue`, bounded by CODEX_QUEUE_TIMEOUT_S): QUEUED when it exits 0,
    the only outcome a wait records delivered. On an error or the bound it falls back to a multiplexer notification:
    NOTIFIED when shown (a result is recorded announced: the coordinator was told nothing, so its next wait returns
    it), MISSED when not."""
    try:
        result = subprocess.run(["codex", "queue", "--thread", thread, "--message", message],
                                capture_output=True, text=True, timeout=CODEX_QUEUE_TIMEOUT_S)
        log(path, f"codex queue exit {result.returncode}: {(result.stdout + result.stderr).strip()}")
        if result.returncode == 0:
            return QUEUED
    except subprocess.TimeoutExpired:
        log(path, f"codex queue timed out after {CODEX_QUEUE_TIMEOUT_S:g} s")
    except OSError as error:
        log(path, f"codex queue failed: {error}")
    try:
        failed = notify_failure(f"Lane {lane}{title}", message, timeout=30)
        log(path, f"fell back to a {mux_label()} notification" if failed is None
            else f"{mux_label()} notification not shown: {failed}")
        return NOTIFIED if failed is None else MISSED
    except (OSError, subprocess.SubprocessError) as error:
        log(path, f"{mux_label()} notification failed: {error}")
    return MISSED


def waits_on(command: str, lane: str) -> bool:
    """Whether a process command line is a `lane` wait on this lane: `send|wait <lane>` or
    `watch ... <lane> ...` here, or a held command another machine forwarded here (`lane forwarded`, whose
    `.remote-pid` names the lane: forwarded.py). A reused pid of anything else is not."""
    return bool(re.search(rf"\blane\b.*\s(?:send|wait)\s+{re.escape(lane)}(?:\s|$)", command)
                or re.search(rf"\blane\b.*\swatch\s(?:.*\s)?{re.escape(lane)}(?:\s|$)", command)
                or re.search(r"\blane\b.*\sforwarded\s+--interface\b", command))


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


def any_wait(lane: str) -> tuple[int, str | None] | None:
    """A live wait armed on this lane here by any caller: its legacy pid file, a caller's wait marker beside its
    assignment record (wait-<caller>.pid), its watch, or a wait another machine forwarded here (`.remote-pid`)."""
    paths = [state_path(lane, ".pid")]
    if LANE_NAME.fullmatch(lane):
        paths += wait_markers(lane_meta(lane)) + wait_markers(lane_meta(lane), WATCH_PREFIX)
    paths += [state_path(lane, ".watch"), state_path(lane, ".remote-pid")]
    for path in paths:
        if found := running_wait(path, lane):
            return found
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


def replaced_marker(marker: Path) -> Path:
    """Where the wait or watch whose pid `marker` holds is told what replaced it, beside that marker and never another
    one's: a caller's `wait-<caller>.pid` or `watch-<caller>.pid` (and a flat `<target>.pid`) swap `.pid` for
    `.replaced`; a marker with no suffix (a lane's `.meta/pid` or `.meta/watch`: one of a lane on another machine, or
    forwarded here) keeps its name: `pid.replaced`, `watch.replaced`."""
    return marker.with_suffix(".replaced") if marker.suffix == ".pid" else marker.with_name(f"{marker.name}.replaced")


def replace_watch(old_pid: int, old_lanes: list[str], by: str, *, wait_s: float = 5.0,
                  markers: list[Path] | None = None) -> int | None:
    """Stop an earlier watch by the same coordinator (its process group), marking it replaced (`markers`: its
    per-caller watch markers' `.replaced` beside them; default each lane's `.watch.replaced`), and wait
    briefly for it to finish flushing and exit so only one stream remains and any staged result stays owed."""
    markers = markers if markers is not None else [state_path(lane, ".watch.replaced") for lane in old_lanes]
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


def watch_replaced_by(lanes: list[str], markers: list[Path] | None = None) -> str | None:
    """If this watch process was replaced by a newer watch, return what replaced it and clean its markers (`markers`,
    default each lane's `.watch.replaced`)."""
    found: str | None = None
    for marker in markers if markers is not None else [state_path(lane, ".watch.replaced") for lane in lanes]:
        try:
            record = json.loads(marker.read_text())
        except (OSError, ValueError):
            continue
        if isinstance(record, dict) and record.get("pid") == os.getpid():
            marker.unlink(missing_ok=True)
            if found is None and record.get("by"):
                found = str(record["by"])
    return found


def replace_running(pid_path: Path, running: tuple[int, str | None] | None, by: str) -> int | None:
    """Stop the earlier wait on this lane (its whole process group), telling it what replaced it."""
    if not running:
        return None
    pid = running[0]
    replaced = pid_path.with_suffix(".replaced")
    replaced.parent.mkdir(parents=True, exist_ok=True)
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


# Whether this runs as `... &` inside a compound command of a non-interactive shell: mux_shared's, one copy with
# mux-job's (SIGINT and SIGQUIT ignored; LANE_ASYNC_OK=1 skips it).
async_list = mux_shared.async_list


def own_group() -> None:
    """Give a foreground wait its own process group, so a replacement stops
    only it and its herdr subprocess, never the caller's shell."""
    with contextlib.suppress(OSError):
        os.setpgid(0, 0)


def detach() -> bool:
    """Return True in the detached grandchild, False in the original process (mux_shared.detach). On Rex the caller's
    terminal is remembered first: the grandchild has no terminal ancestor left for its notices
    (mux_shared.terminal_notice)."""
    return mux_shared.detach(remember=current_name() == "rex")
