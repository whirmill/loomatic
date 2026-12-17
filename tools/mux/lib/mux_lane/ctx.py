"""Mutable state of one lane process."""
from __future__ import annotations

import json
import os
import signal
import subprocess
from pathlib import Path
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from .api import Sub

CURRENT: list[subprocess.Popen[str]] = []  # the running herdr and ssh calls, stopped with this wait
_STOP_SIGNALS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


def stopped_with(call: subprocess.Popen[str]) -> None:
    """A finished CURRENT call that died of a stop signal while a replacement marker of this process
    (REPLACED_MARKERS) names it was stopped with this process: raise that signal here first, so the wait or watch
    takes its stop path (ended replaced) instead of reporting `exit -15` as the lane's outcome. A replacer writes
    the marker before any signal and signals this process before its group (processes.replace_running), so this
    is a second guard. Without such a marker the call was killed on its own (by someone else, or by a process-tree
    stop that reached it first): the wait or watch reports that failure, as it always did. Only where a stop
    handler of this tool is installed; otherwise nothing changes."""
    if call.returncode is None or call.returncode >= 0 or -call.returncode not in _STOP_SIGNALS:
        return
    handler = signal.getsignal(-call.returncode)
    if not callable(handler) or handler is signal.default_int_handler:
        return
    if any(_names_this_process(marker) for marker in REPLACED_MARKERS):
        signal.raise_signal(-call.returncode)


def _names_this_process(marker: Path) -> bool:
    try:
        record = json.loads(marker.read_text())
    except (OSError, ValueError):
        return False
    return isinstance(record, dict) and record.get("pid") == os.getpid()


# The replacement markers of this wait or watch (processes.replaced_marker: `.meta/pid.replaced`, `.meta/watch.replaced`,
# `.meta/wait-<caller>.replaced`, `.meta/watch-<caller>.replaced`), set where its stop
# handler is installed: stopped_with reads them.
REPLACED_MARKERS: list[Path] = []
CHECKPOINTED = False  # this wait ended on a non-settling event (exit 4): a checkpoint or a job notice
NOTICE = False  # ...the job notice (the Codex wake's title)
# The once-per-send outcomes reported after the last wait (engine.ONCE), for its send marker;
# None when unknown (a plain `herdr agent wait`, an answer that is an error).
REPORTED: list[str] | None = None
# The outcomes this wait or watch gives its caller, written to the assignment record and the caller's cursor once it
# has them (delivery.stage, delivery.commit).
DELIVERY: list = []
CALLER = "default"  # who reads this watch's outcomes (assignments.caller): the cursors it judges by and advances
# True from just before printing/waking an outcome until its record and cursor are written (delivery.commit)
# and stop signals are unblocked: stopped() is a no-op while True so a late SIGTERM never adds a "stopped"
# line after a delivered outcome or cuts its record's write short.
DELIVERING = False
# True once a stop handler (sending/watching stopped()) runs: a second stop signal meanwhile (a replacement
# signals the wait, then its group; a re-raise by stopped_with; a tree stop beside a replacement) is the same
# stop, never a second run that would find the replacement marker already taken and log the wait as stopped.
STOPPING = False
# The last watch's own event message per lane (watching.watch), each logged to its lane's .log.
WATCH_LINES: dict[str, str] = {}
# The multiplexer of the lane being worked on (backend.py): its start record's `backend` (state.use_record); None
# means the launcher's, LAUNCHER_BACKEND.
BACKEND: str | None = None
# The multiplexer the launcher stands for, for new lanes and calls that name no recorded lane: the backend the
# `lane` launcher chose (mux_dispatch), or a forwarded command's envelope on a lane's machine. None: no backend chosen
# (there is no built-in one): only commands keyed by a lane record run, on that record's backend;
# anything else exits 2 naming `mux backend set` (backend.no_choice).
LAUNCHER_BACKEND: str | None = None
TOOL = "lane"  # the command name in hints
# The coordinator lane a `start` runs in (api.Sub), set when its record names role coordinator (api.start_role);
# None for a root coordinator.
SUB: Sub | None = None
# A command another machine forwarded here (forwarded.py, `lane forwarded`): its envelope (forwarded.Envelope); None
# for a command typed here. Set before the command parses: its coordinator, the caller's session label, its trust
# decision and the parent lane it runs for come from it, never from this machine's pane variables.
FORWARDED: object | None = None
# The scratch directory a forwarded command keeps its wait markers (state.OVERLAY_SUFFIXES) and quota markers in,
# never this machine's own (forwarded.py).
OVERLAY: Path | None = None
# What a forwarded command adds to its trailer beyond its records (forwarded.py): set while it runs, else None.
FORWARD_RESULT: dict | None = None
# What a stopped wait or watch runs before os._exit skips every `finally` (a forwarded command's scratch and its
# `.remote-pid` markers there): each called once, errors ignored.
AT_STOP: list = []
# The lane directories this call moved to the archive (pruning.archive): each one's archive, where this call's later
# writes of that lane's files go (pruning.moved), never into a recreated directory of its name. Per call: each wait
# and watch starts it empty (clear_call), so a lane reopened since is never routed to its previous archive.
ARCHIVED: dict[Path, Path] = {}
# The lane directories this call's wait or watch armed in, each with its identity then (state.arm_live; None: it had
# none): a late log of a lane file goes only into the directory still there with that identity (state.log), so a lane
# closed meanwhile by another process (archived, maybe reopened) never has its directory recreated nor a stale line.
LIVE: dict[Path, tuple[int, int] | None] = {}


def clear_call() -> None:
    """Start a wait's or watch's own archive and live-directory maps (one process may run several)."""
    ARCHIVED.clear()
    LIVE.clear()


def run_at_stop() -> None:
    while AT_STOP:
        try:
            AT_STOP.pop()()
        except Exception:  # noqa: BLE001 - a stopping process cleans what it can
            pass
