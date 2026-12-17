"""A lane's own background jobs."""
from __future__ import annotations

import re
import subprocess
from pathlib import Path
from typing import NamedTuple

from mux_job import core as job_core

from . import checkouts
from .api import shell_pid
from .config import HARNESS_GRACE_S, JOB_MIN_S, LANE_NAME, SHELLS
from .errors import LaneError
from .state import start_record


def elapsed_s(etime: str) -> float | None:
    """`ps -o etime` ([[dd-]hh:]mm:ss) in seconds, or None."""
    match = re.fullmatch(r"(?:(?:(\d+)-)?(\d+):)?(\d+):(\d+)", etime.strip())
    if not match:
        return None
    days, hours, minutes, seconds = (int(part or 0) for part in match.groups())
    return ((days * 24 + hours) * 60 + minutes) * 60 + seconds


class Job(NamedTuple):
    """A lane's own background job: the shell, the command it runs (by name only) and its age."""
    pid: int
    shell: str
    command: str | None
    age_s: float

    def __str__(self) -> str:
        return f"pid {self.pid} ({self.shell}" + (f", {self.command})" if self.command else ")")


class ProcessListing:
    """This machine's `ps -A -o pid=,ppid=,etime=,comm=` listing, read on first use and then shared: one `status`
    run reads it once for all its lanes. A failed read is not kept, so the next lane tries again."""

    def __init__(self) -> None:
        self.text: str | None = None

    def read(self) -> str:
        if self.text is None:
            self.text = subprocess.run(["ps", "-A", "-o", "pid=,ppid=,etime=,comm="], capture_output=True, text=True,
                                       timeout=10, stdin=subprocess.DEVNULL).stdout
        return self.text


def own_job(pane: str, since: float, listing: ProcessListing | None = None) -> Job | None:
    """The lane's own background job, if one runs (str(): "pid N (zsh, gh)"), else None.

    Reads the pane's shell (Herdr's process info; on Rex the lane runner) and this machine's process listing, then
    job_in decides. `since` (the last send) only says a task was sent at all. Only pids,
    parents, ages and command names are read, never arguments or environments. `listing`: a listing shared
    with other calls (ProcessListing), else one read for this call.
    """
    if not since or not pane:
        return None
    try:
        root = shell_pid(pane)
        text = (listing or ProcessListing()).read()
    except (LaneError, KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError):
        return None
    return job_in(text, root)


def job_in(listing: str, root: int) -> Job | None:
    """The first own job below the pane shell `root` in a `ps -o pid=,ppid=,etime=,comm=` listing.

    A shell below the lane's harness (a descendant of the pane's shell, Herdr's shell_pid, not
    its direct child, which is the harness or a command typed there) that started at least
    HARNESS_GRACE_S after that harness and has run for JOB_MIN_S: a background command or watch
    of the lane's (Claude Code's "N shells"), whether it started before or after the last send
    (a lane keeps its watch across an addendum). MCP servers and helpers start with the harness;
    status lines and hooks end within seconds.
    """
    children: dict[int, list[int]] = {}
    ages: dict[int, float | None] = {}
    names: dict[int, str] = {}
    for row in listing.splitlines():
        parts = row.split(None, 3)
        if len(parts) == 4 and parts[0].isdigit() and parts[1].isdigit():
            pid = int(parts[0])
            children.setdefault(int(parts[1]), []).append(pid)
            ages[pid], names[pid] = elapsed_s(parts[2]), Path(parts[3].strip()).name.lstrip("-")
    # Breadth first from the harness level: the root's children are the harness, never a job.
    level = list(children.get(root, []))
    seen = {root, *level}
    harness = {pid: pid for pid in level}  # each process's harness ancestor
    while level:
        below = []
        for parent in level:
            for child in children.get(parent, []):
                if child not in seen:
                    seen.add(child)
                    harness[child] = harness[parent]
                    below.append(child)
        for pid in below:
            age, started = ages.get(pid), ages.get(harness[pid])
            if (names.get(pid) in SHELLS and age is not None and started is not None and age >= JOB_MIN_S
                    and started - age >= HARNESS_GRACE_S):
                inner = pid
                for _ in range(32):  # the command it runs, by name only
                    if not children.get(inner):
                        break
                    inner = children[inner][0]
                return Job(pid, names[pid], names.get(inner, "?") if inner != pid else None, age)
        level = below
    return None


def own_mux_job(target: str, pane: str | None, since: float) -> Job | None:
    """The target's own running mux-job on this machine (`mux-job status`, checkouts.job_rows), filtered to its
    instance: a lane's names it as its owner lane and, when both recorded one, has this start's generation (a job of
    an earlier lane of the same name is not its own); a bare pane's names the pane as its owner. As own_job, None with
    no send, none running, or when mux-job cannot tell (its rows are read only once a lane sits idle)."""
    if not since or not target:
        return None
    record = start_record(target) if LANE_NAME.fullmatch(target) else None
    lane = target if record else None  # a lane started here; else a bare pane, even one with an agent name
    generation = (record or {}).get("generation")
    try:
        rows = checkouts.job_rows()
    except (LaneError, OSError, ValueError):
        return None
    for row in rows:
        if row.get("state") in job_core.FINAL:
            continue
        if lane is not None:
            if row.get("owner_lane") != lane:
                continue
            if generation and row.get("owner_generation") and row["owner_generation"] != generation:
                continue
        elif not pane or row.get("owner_pane") != pane or row.get("owner_lane"):
            continue
        pid = row.get("pid")
        return Job(pid if isinstance(pid, int) else 0, "mux-job", str(row.get("name") or "?"),
                   float(row.get("duration_s") or 0))
    return None
