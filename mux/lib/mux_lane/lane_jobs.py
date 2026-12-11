"""A lane's mux-jobs: what `close` does with them, and what `status` and `watch` say about them.

mux-job keeps one record per job in ${XDG_STATE_HOME:-~/.local/state}/mux-job/<rex|herdr>/ (<name>.json, .log,
.log.1, .result; mux_job/core.py), naming the lane that started it (owner_lane, from LOOMATIC_LANE). A lane owns
its jobs by name, as mux-job judges them (a resumed lane keeps the jobs it started before the suspend), on the
machine the lane runs on: a remote lane's jobs are handled there, by the peer's guarded close (close-mirror).

- close: refused while the lane owns a running job, listing each (name, duration, summary), unless --stop-jobs
  (each stopped with mux-job stop first). After the pane closed and before the record or mirror is released,
  the lane's done jobs are deleted and its failed, stopped and gone ones MOVED whole into
  <state dir>/herdr-lane/<lane>/jobs/<name>/ (0700), where they follow the lane directory's prune. A finished
  job whose --keep-open window is still open is left alone (someone's post-mortem shell). `suspend` passes no
  job mode: its lanes' jobs are left as they are.
- status: one line per lane with its jobs; one footer warning for this machine's orphaned jobs (their lane is
  no longer open here) and failure windows left open long.
- watch: a passive Jobs note in its closing summary, read when the summary is written; job events never wake it.

Records are read here directly (state as mux-job computes it from its pids); the window checks and `stop` run
the backend's own module (mux_rex/job.py, mux_herdr/job.py) as a subprocess, so mux-job's rules hold.
"""
from __future__ import annotations

import contextlib
import fcntl
import json
import os
import shutil
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path

import mux_shared
from mux_job import core as job_core

from .errors import LaneError
from .state import lane_dir

BACKENDS = ("rex", "herdr")
SUFFIXES = (".json", ".log", ".log.1", ".result")  # a job's files (mux_job.core.remove_files)
FINAL = job_core.FINAL
# A failed (stopped, gone) job's --keep-open window open this long is flagged in `status`
# (LANE_JOBS_LONG_OPEN_H / HERDR_LANE_JOBS_LONG_OPEN_H, hours).
LONG_OPEN_S = float(mux_shared.lane_env("JOBS_LONG_OPEN_H") or 4) * 3600
STOP_TIMEOUT_S = 120.0  # one `mux-job stop`: SIGTERM, MUX_JOB_STOP_S (10), SIGKILL, the window close
LISTED = 4  # jobs named in one status line or note; the rest are counted


class JobsRunning(LaneError):
    """A close refused because the lane still owns a running mux-job."""


@dataclass
class LaneJob:
    backend: str
    name: str
    record: dict
    state: str

    @property
    def started(self) -> float:
        value = self.record.get("started_at") or self.record.get("created_at")
        return float(value) if isinstance(value, (int, float)) else time.time()

    @property
    def duration_s(self) -> float:
        recorded = self.record.get("duration_s")
        if self.state in FINAL and isinstance(recorded, (int, float)):
            return float(recorded)
        return max(0.0, time.time() - self.started)

    def row(self) -> dict:
        """What status-batch and a watch row carry about one job (no command line, no output)."""
        return {"name": self.name, "backend": self.backend, "state": self.state,
                "duration_s": round(self.duration_s, 1), "summary": self.record.get("summary"),
                "exit_code": self.record.get("exit_code")}


def jobs_root() -> Path:
    return Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "mux-job"


def job_path(backend: str, name: str, suffix: str) -> Path:
    return jobs_root() / backend / f"{name}{suffix}"


def read_record(backend: str, name: str) -> dict | None:
    try:
        value = json.loads(job_path(backend, name, ".json").read_text())
    except (OSError, ValueError):
        return None
    return value if isinstance(value, dict) else None


def all_jobs() -> list[LaneJob]:
    """Every job record of this machine, both backends (an unreadable one is skipped)."""
    jobs = []
    for backend in BACKENDS:
        directory = jobs_root() / backend
        if not directory.is_dir():
            continue
        for path in sorted(directory.glob("*.json")):
            if not job_core.NAME.fullmatch(path.stem):
                continue
            record = read_record(backend, path.stem)
            if record is not None:
                jobs.append(LaneJob(backend, path.stem, record, job_core.state_of(record)))
    return jobs


def owned(lane: str) -> list[LaneJob]:
    return [job for job in all_jobs() if job.record.get("owner_lane") == lane]


@contextlib.contextmanager
def jobs_locked(backend: str):
    """mux-job's own lock of that backend's records (mux_job.core.locked)."""
    directory = jobs_root() / backend
    fd = os.open(directory / ".lock", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
    with os.fdopen(fd, "a") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX)
        yield


def job_cli(backend: str, *args: str, timeout: float = 60) -> subprocess.CompletedProcess[str]:
    """mux-job on that backend (its module run as a file, as its runner is), in this environment."""
    module = Path(__file__).resolve().parents[1] / f"mux_{backend}" / "job.py"
    try:
        return subprocess.run([sys.executable, "-B", str(module), *args], capture_output=True, text=True,
                              timeout=timeout, stdin=subprocess.DEVNULL, check=False)
    except (OSError, subprocess.SubprocessError) as error:
        raise LaneError(f"mux-job {args[0]} ({backend}) failed: {error}") from None


def described(backend: str, names: list[str]) -> dict[str, dict]:
    """mux-job status --json for these jobs: its state (a job whose window closed before its runner started is
    gone) and whether its window is open; {} when it cannot tell."""
    if not names:
        return {}
    with contextlib.suppress(LaneError, ValueError, TypeError):
        done = job_cli(backend, "status", "--json", *names)
        if done.returncode == 0:
            rows = json.loads(done.stdout).get("jobs") or []
            return {str(row["name"]): row for row in rows if isinstance(row, dict) and row.get("name")}
    return {}


def refine(jobs: list[LaneJob]) -> dict[tuple[str, str], bool | None]:
    """Ask mux-job about the jobs that need it: an unfinished one (is it really running?) and a finished
    --keep-open one (is its window still open?). Updates states in place; returns each asked job's window."""
    windows: dict[tuple[str, str], bool | None] = {}
    for backend in BACKENDS:
        asked = [job for job in jobs if job.backend == backend
                 and (job.state not in FINAL or job.record.get("keep_open"))]
        rows = described(backend, [job.name for job in asked])
        for job in asked:
            row = rows.get(job.name)
            if row is None:
                windows[(backend, job.name)] = None  # cannot tell: treated as open
                continue
            if row.get("state") in FINAL:
                job.state = str(row["state"])
            windows[(backend, job.name)] = row.get("window_open")
    return windows


def seconds(value: float) -> str:
    return job_core.seconds(value)


def job_text(row: dict) -> str:
    """`build running 4m12s (pnpm test)`, `lint failed exit 1, 12.0 s (ruff)`."""
    state = str(row.get("state") or "?")
    detail = f" exit {row['exit_code']}," if state != "running" and row.get("exit_code") not in (None, 0) else ""
    summary = f" ({row['summary']})" if row.get("summary") else ""
    return f"{row.get('name')} {state}{detail} {seconds(float(row.get('duration_s') or 0))}{summary}"


def jobs_line(rows: list[dict]) -> str:
    """One line about a lane's jobs: running ones first, at most LISTED named."""
    ordered = sorted(rows, key=lambda row: (row.get("state") in FINAL, str(row.get("name"))))
    text = "; ".join(job_text(row) for row in ordered[:LISTED])
    if len(ordered) > LISTED:
        text += f"; and {len(ordered) - LISTED} more (mux-job status)"
    return text


def lane_rows(lane: str) -> list[dict]:
    """A lane's jobs here, as rows (records only: no multiplexer call)."""
    return [job.row() for job in owned(lane)]


# close ------------------------------------------------------------------------------------------

def running_text(jobs: list[LaneJob]) -> str:
    return "; ".join(f"{job.name} ({job.state} {seconds(job.duration_s)}" +
                     (f": {job.record['summary']})" if job.record.get("summary") else ")") for job in jobs)


def close_gate(lane: str, mode: str) -> str:
    """Before the lane's pane closes. mode "close": LaneError while it owns a running job, naming each; "stop"
    (--stop-jobs): stop each with mux-job stop, LaneError when one is still running after it. The note to
    print ("" when nothing was stopped)."""
    jobs = owned(lane)
    running = [job for job in jobs if job.state not in FINAL]
    if running:
        refine(running)
        running = [job for job in running if job.state not in FINAL]
    if not running:
        return ""
    count = f"{len(running)} running mux-job{'s' if len(running) != 1 else ''}"
    if mode != "stop":
        raise JobsRunning(f"refused: it still owns {count}: {running_text(running)}. Wait for "
                        f"{'them' if len(running) != 1 else 'it'} (mux-job wait <name>), or close with --stop-jobs "
                        "to stop them first")
    failed = []
    for job in running:
        try:
            done = job_cli(job.backend, "stop", job.name, timeout=STOP_TIMEOUT_S)
        except LaneError as error:
            failed.append(f"{job.name} ({error})")
            continue
        record = read_record(job.backend, job.name)
        if done.returncode != 0 or record is None or job_core.state_of(record) not in FINAL:
            detail = " ".join((done.stdout + done.stderr).split())[-200:]
            failed.append(f"{job.name} ({detail or f'exit {done.returncode}'})")
    if failed:
        raise JobsRunning(f"--stop-jobs could not stop {', '.join(failed)}; the lane was left open")
    return f"stopped {count} ({', '.join(job.name for job in running)})"


def archive_target(lane: str, name: str) -> Path:
    """<lane dir>/jobs/<name>/, 0700; a name already archived there gets -2, -3..."""
    parent = lane_dir(lane) / "jobs"
    lane_dir(lane).mkdir(parents=True, exist_ok=True)  # as `put` and `dir` make it
    parent.mkdir(mode=0o700, exist_ok=True)
    parent.chmod(0o700)
    for number in range(1, 1000):
        target = parent / (name if number == 1 else f"{name}-{number}")
        try:
            target.mkdir(mode=0o700)
        except FileExistsError:
            continue
        target.chmod(0o700)
        return target
    raise LaneError(f"no free archive directory for job {name} in {parent}")


def move_whole(source: Path, target: Path) -> None:
    """Rename when on one filesystem, else copy every byte (and its times) and then remove the source."""
    try:
        os.replace(source, target)
    except OSError:
        shutil.copy2(source, target)
        source.unlink()


def archive(lane: str) -> str:
    """After the pane closed, before the lane's record or mirror is released: delete its done jobs, move its
    failed, stopped and gone ones into its directory. What was done, for the close's message ("" if nothing)."""
    jobs = owned(lane)
    if not jobs:
        return ""
    windows = refine(jobs)
    removed: list[str] = []
    moved: list[str] = []
    kept: list[str] = []
    errors: list[str] = []
    for job in jobs:
        if job.state not in FINAL:
            kept.append(f"{job.name} (still {job.state})")
            continue
        if job.record.get("keep_open") and windows.get((job.backend, job.name)) is not False:
            kept.append(f"{job.name} ({job.state}, its --keep-open window is open: mux-job clean {job.name})")
            continue
        try:
            with jobs_locked(job.backend):
                current = read_record(job.backend, job.name)
                if not current or current.get("token") != job.record.get("token"):
                    continue  # replaced or removed meanwhile: not this lane's job any more
                files = [job_path(job.backend, job.name, suffix) for suffix in SUFFIXES]
                files = [path for path in files if path.exists()]
                if job.state == "done":
                    for path in files:
                        path.unlink()
                    removed.append(job.name)
                    continue
                target = archive_target(lane, job.name)
                # The record last: a record without its log is never left behind.
                for path in sorted(files, key=lambda item: item.suffix == ".json"):
                    move_whole(path, target / path.name)
                moved.append(f"{job.name} ({job.state}) to {target}")
        except (OSError, LaneError) as error:
            errors.append(f"{job.name} ({error})")
    parts = []
    if removed:
        parts.append(f"removed {len(removed)} done ({', '.join(removed)})")
    if moved:
        parts.append(f"moved {', '.join(moved)}")
    if kept:
        parts.append(f"left {', '.join(kept)}")
    if errors:
        parts.append(f"could not archive {', '.join(errors)}")
    return f"mux-jobs: {'; '.join(parts)}" if parts else ""


# status ------------------------------------------------------------------------------------------

def lane_open(lane: str) -> bool:
    """mux-job's own liveness of an owner lane (its start record or mirror here, by name)."""
    return job_core.lane_live(lane)


def footer() -> list[str]:
    """This machine's job warnings for `status` (none when all is well): orphaned jobs (their owner lane is no
    longer open here) and failed jobs whose --keep-open window has been open for LONG_OPEN_S."""
    jobs = all_jobs()
    orphans = [job for job in jobs if job.record.get("owner_lane") and not lane_open(str(job.record["owner_lane"]))]
    now = time.time()
    lingering = [job for job in jobs if job.record.get("keep_open") and job.state in FINAL and job.state != "done"
                 and isinstance(job.record.get("ended_at"), (int, float))
                 and now - float(job.record["ended_at"]) >= LONG_OPEN_S]
    if lingering:
        windows = refine(lingering)
        lingering = [job for job in lingering if windows.get((job.backend, job.name)) is True]
    parts = []
    if orphans:
        named = ", ".join(f"{job.name} (lane {job.record['owner_lane']}, {job.state})" for job in orphans[:LISTED])
        more = f" and {len(orphans) - LISTED} more" if len(orphans) > LISTED else ""
        parts.append(f"{len(orphans)} orphaned mux-job{'s' if len(orphans) != 1 else ''} whose lane is gone: "
                     f"{named}{more}")
    if lingering:
        named = ", ".join(f"{job.name} ({job.state} {seconds(now - float(job.record['ended_at']))} ago)"
                          for job in lingering[:LISTED])
        more = f" and {len(lingering) - LISTED} more" if len(lingering) > LISTED else ""
        parts.append(f"{len(lingering)} failure window{'s' if len(lingering) != 1 else ''} left open: {named}{more}")
    if not parts:
        return []
    return ["; ".join(parts) + " (mux-job status; mux-job clean <name> closes and removes one, mux-job stop "
            "<name> a running one)"]
