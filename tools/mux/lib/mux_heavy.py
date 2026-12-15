"""Run a heavy local command only when one of a few machine-wide slots is free.

  lane-heavy [--wait-min N] [--] <command>...
  lane-heavy status [--json]
  lane-heavy doctor [PATH...]

Lanes run heavy commands through it (pnpm/npm install, tsc or typecheck, lint,
prisma generate, local builds) so that many parallel lanes do not saturate the
machine. The command runs under `nice -n 10` (LANE_HEAVY_NICE) once it holds a
slot; its output, exit code and death by signal are its own, except that a
command killed by a crash signal (ABRT, SEGV, BUS, ILL, FPE, TRAP, SYS, QUIT)
makes lane-heavy exit 128 + signal, as a shell reports it, instead of dying
the same way: a Python that crashes itself is a crash report, and on macOS a
"Python quit unexpectedly" dialog, for every out-of-memory typecheck. TERM and
HUP sent to lane-heavy are passed on to the command; Ctrl-C reaches it from
the terminal directly. A command that calls lane-heavy again runs at once in the
slot it already holds (LANE_HEAVY_SLOT). A command named `status` or
`doctor` goes after `--`.

Slots are shared by every session and project of this user: one lock file per
slot in /tmp/lane-heavy-<uid>, held with flock(2) by the lane-heavy process.
The path ignores TMPDIR, which some harnesses rewrite for sandboxed commands;
only LANE_HEAVY_DIR overrides it (point every session at the same place).
LANE_HEAVY_DIR_REQUIRED=1 refuses the shared default: without LANE_HEAVY_DIR,
commands and `status` fail (the hermetic gate sets it for its tests, so no test
touches the real slots). A directory that is a symlink (the default only) or
belongs to another user is refused, and when the directory cannot be used the
command does not run. The kernel releases a lock when its holder dies, even by
SIGKILL, so the slot of a dead owner is free again at once.
LANE_HEAVY_MAX sets the number of slots (default max(2, round(cores / 4))); set
it in the shell environment so every lane sees the same value.

Without a free slot it waits, polling every 2 s (LANE_HEAVY_POLL_S), up to
--wait-min minutes (LANE_HEAVY_WAIT_MIN, default 30; 0 tries once). Waiters are
served first come, first served (FIFO), whatever their polling interval: a
command that waits takes a ticket in the queue (waiting/<pid>.json, numbered in
arrival order) and takes a free slot only when no live waiter ahead of it still
needs one, and a new command, even with --wait-min 0, never takes a slot ahead
of a command already waiting. A waiter holds flock(2) on its own ticket, so one
that dies, even by SIGKILL, leaves the queue at once for the commands behind
it; the next waiter removes its ticket. Fairness refuses nothing new: the queue
only orders the commands that would have waited anyway. When the
wait expires the command does not run: lane-heavy names the holders and exits
75 (EX_TEMPFAIL). While it waits, the Herdr pane it runs in (HERDR_PANE_ID)
shows "heavy: queued" in the sidebar (`herdr pane report-metadata`), and a Rex
block (REX_BLOCK) shows it as an OSC 7501 child record (lane-heavy-<pid>) on
its terminal; display only, best effort, cleared when it gets a slot or gives
up.

`status` lists busy slots (slot, PID, its Herdr pane or Rex block, its lane and
project, cwd, command, time held), the commands waiting for one in queue order
(with the same labels), the load average against the core count, the measured
CPU use (below), the setup lane
budget (about cores / 1.5 lanes while lanes install and typecheck) and the live
count `lane start` holds against it (--json: "live"): this machine's live lanes
(starts in flight included), their distinct live coordinators and the lanes
mirrored here from other machines, on Rex and Herdr alike. It only
observes: it takes no lock, removes nothing and does not run Spotlight checks
(use `doctor` for Spotlight). A slot is busy while the heavy process its record
names lives; a record or a waiting marker left by a process killed before its
cleanup (SIGKILL) is reported as stale (--json: "stale": true on the slot,
"stale_waiting"). The next holder of that slot replaces the record, and the next
command that waits removes dead markers.
LANE_HEAVY_LANE_BUDGET (a whole number, at least 1) overrides the lane budget on
this machine (set it in ~/.config/zsh/secrets.zsh: login shells, and so
`lane start --machine` there, read it); empty or unset means the default,
and an invalid value is ignored with a note. `status` says where the budget
comes from (--json: lane_budget_source, the variable it was read from, or "default";
lane_budget_note for an ignored value). `lane start` refuses a machine
whose lanes reach it, and warns (its lane_admission guard) when the live count
does.

`status` samples the CPU use over a short window (--json: cpu_busy_pct, null when
not sampled, cpu_note says why; cpu_sample_s): two reads of /proc/stat on Linux
(busy is the total minus idle and iowait), `iostat -n 0 -c 2 -w N` on macOS
(100 - idle of the window's row; whole seconds). LANE_HEAVY_CPU_SAMPLE_S sets
the window (default 1, at most 10; 0 turns sampling off). `lane start` admits
on it: it refuses a machine whose measured CPU is at or above
LANE_HEAVY_MAX_CPU_PCT (default 90; --json: cpu_max_pct), or whose 1-minute
load is above the cores and rising, above the 5-minute load by more than
LANE_HEAVY_LOAD_RISE_PCT percent (default 10; --json: load_rise_pct): work
that is starting has not shown in the sample yet. A high load that is flat or
falling with the CPU under the threshold is admitted. Without a sample it
falls back to the load-average rule (the 1-minute load above the cores) and
says so. These defaults are the author's; set the variables, like the lane
budget, in that machine's shell environment. Busy slots stay the explicit
signal of heavy work in flight.

Slots and waiters record their lane (LOOMATIC_LANE, else the lane whose record
names the Herdr pane or Rex block) and their project, the name of the Git
repository holding the current directory (the main repository for a worktree;
empty outside one); `status` reads them from the records and never runs git.

A command run in a slot gets LANE_HEAVY_SLOT (worktrunk's hydrate script reads it)
and LANE_HEAVY_THREADS = max(1, cores // LANE_HEAVY_MAX), the share of the cores
one slot stands for: an opt-in hint for build and test runners that take a
thread count (e.g. `pytest -n "${LANE_HEAVY_THREADS:-auto}"`, `make
-j"$LANE_HEAVY_THREADS"`); lane-heavy sets no runner variable itself
(OMP_NUM_THREADS, RAYON_NUM_THREADS, MAKEFLAGS stay the caller's). A nested
lane-heavy keeps both.

`doctor` is a read-only check of the volume holding each PATH (default: the
current directory; worktrees are siblings of the repository, on its volume): on
macOS it warns, exit 1, when Spotlight indexing is on there and prints the
commands to turn it off. It never runs them; system settings are the user's.
"""
from __future__ import annotations

import base64
import contextlib
import fcntl
import json
import math
import os
import shlex
import signal
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import mux_shared
from mux_shared import read_json, write_json

EX_USAGE, EX_TEMPFAIL = 2, 75
CRASH_SIGNALS = frozenset(getattr(signal, name) for name in
                          ("SIGABRT", "SIGSEGV", "SIGBUS", "SIGILL", "SIGFPE", "SIGTRAP", "SIGSYS", "SIGQUIT")
                          if hasattr(signal, name))
SANDBOX_HINT = ("; a sandboxed command may not reach it: set LANE_HEAVY_DIR to a directory every session can "
                "write, the same for all")
SYSTEM_VOLUMES = ("/", "/System/Volumes/Data")


class HeavyError(Exception):
    pass


ENV_PREFIX = "LANE_HEAVY_"  # every setting's one name: LANE_HEAVY_<X>
LANE_BUDGET_SOURCE = ENV_PREFIX + "LANE_BUDGET"  # lane_budget_info's override
SLOT_ENV = "LANE_HEAVY_SLOT"  # what a command run in a slot gets (worktrunk's hydrate script reads it)
THREADS_ENV = "LANE_HEAVY_THREADS"  # its opt-in share of the cores: max(1, cores // max_slots)
QUEUE_LOCK = "queue.lock"  # serializes taking a ticket and every queue decision (held for a moment, never by status)


def heavy_env(suffix: str) -> tuple[str, str] | None:
    """(name, value) of LANE_HEAVY_<suffix> when set to a non-blank value."""
    name = ENV_PREFIX + suffix
    value = os.environ.get(name, "").strip()
    return (name, value) if value else None


def state_dir() -> tuple[Path, str]:
    """The slot directory and where it comes from; TMPDIR deliberately plays no part.

    LANE_HEAVY_DIR_REQUIRED refuses the shared default (the hermetic gate sets it for its tests)."""
    explicit = heavy_env("DIR")
    if explicit:
        return Path(explicit[1]).expanduser(), explicit[0]
    default = Path("/tmp") / f"lane-heavy-{os.getuid()}"
    required = heavy_env("DIR_REQUIRED")
    if required:
        raise HeavyError(f"{required[0]} is set and LANE_HEAVY_DIR is not: refusing the shared "
                         f"default {default} (a test must point LANE_HEAVY_DIR at a temporary directory)")
    return default, "default"


def slot_dir(*, create: bool) -> Path:
    """The checked slot directory: a real directory of this user (created 0700 when asked)."""
    directory, source = state_dir()
    try:
        if create:
            with contextlib.suppress(FileExistsError):  # a non-directory is reported below
                directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        link = os.lstat(directory)
        if stat.S_ISLNK(link.st_mode) and source == "default":
            raise HeavyError(f"the slot directory {directory} is a symlink; refusing it (remove it, or set "
                             "LANE_HEAVY_DIR)")
        real = os.stat(directory)
    except FileNotFoundError:
        return directory  # status before any slot was taken
    except OSError as error:
        raise HeavyError(f"cannot use the slot directory {directory} ({source}): {error.strerror}{SANDBOX_HINT}") from None
    if not stat.S_ISDIR(real.st_mode):
        raise HeavyError(f"the slot directory {directory} ({source}) is not a directory")
    if real.st_uid != os.getuid():
        raise HeavyError(f"the slot directory {directory} ({source}) belongs to another user; refusing it")
    return directory


def cores() -> int:
    count = getattr(os, "process_cpu_count", os.cpu_count)()
    return count or 1


def env_number(suffix: str, default: float, *, minimum: float, integer: bool = False) -> float:
    """The number in LANE_HEAVY_<suffix> (heavy_env), else default."""
    found = heavy_env(suffix)
    if found is None:
        return default
    name, raw = found
    try:
        value = int(raw) if integer else float(raw)
    except ValueError:
        raise HeavyError(f"{name}={raw!r} is not a {'whole ' if integer else ''}number") from None
    if not math.isfinite(value):  # nan and inf compare false either way and would slip past every bound
        raise HeavyError(f"{name}={raw!r} is not a finite number")
    if value < minimum:
        raise HeavyError(f"{name}={raw!r} must be at least {minimum:g}")
    return value


def max_slots() -> int:
    return int(env_number("MAX", max(2, round(cores() / 4)), minimum=1, integer=True))


def lane_budget_info() -> tuple[int, str, str | None]:
    """(lane budget, its source, a note): LANE_HEAVY_LANE_BUDGET when set and valid, else int(cores / 1.5);
    an invalid value falls back to the default with a note, never an error,
    so `status` (and `lane start`, which reads it) keeps working."""
    default = max(1, int(cores() / 1.5))
    try:
        value = int(env_number("LANE_BUDGET", 0, minimum=1, integer=True))
    except HeavyError as error:
        return default, "default", f"{error}; using the default"
    found = heavy_env("LANE_BUDGET")
    return (value, found[0], None) if value and found else (default, "default", None)


def lane_budget() -> int:
    return lane_budget_info()[0]


# Lane start admission on CPU use (the author's defaults; set LANE_HEAVY_<X> in the shell to change them).
CPU_SAMPLE_S = 1.0  # LANE_HEAVY_CPU_SAMPLE_S: the sampling window in seconds; 0 turns sampling off
CPU_SAMPLE_MAX_S = 10.0
MAX_CPU_PCT = 90.0  # LANE_HEAVY_MAX_CPU_PCT: lane start refuses at or above this measured busy percentage
LOAD_RISE_PCT = 10.0  # LANE_HEAVY_LOAD_RISE_PCT: the 1-minute load "rises" above the 5-minute load by more than this


def bounded_setting(suffix: str, default: float, low: float, high: float) -> tuple[float, str | None]:
    """LANE_HEAVY_<suffix> within [low, high], else default; an invalid value falls back with a note, never an
    error, so `status` (and `lane start`, which reads it) keeps working."""
    try:
        value = env_number(suffix, default, minimum=low)
    except HeavyError as error:
        return default, f"{error}; using {default:g}"
    if value > high:
        return default, f"{ENV_PREFIX}{suffix}={value:g} is above {high:g}; using {default:g}"
    return value, None


def proc_stat_busy(before: str, after: str) -> float | None:
    """Linux: the busy percentage between two reads of /proc/stat, from their aggregate `cpu` lines
    (user nice system idle iowait irq softirq steal; guest time is already in user and nice): busy is the total
    minus idle and iowait. None when a line is missing or no time passed."""
    def ticks(text: str) -> tuple[int, int] | None:
        for line in text.splitlines():
            fields = line.split()
            if fields[:1] == ["cpu"] and len(fields) >= 5:
                try:
                    values = [int(field) for field in fields[1:9]]
                except ValueError:
                    return None
                return sum(values), values[3] + (values[4] if len(values) > 4 else 0)
        return None
    first, second = ticks(before), ticks(after)
    if first is None or second is None:
        return None
    total, idle = second[0] - first[0], second[1] - first[1]
    if total <= 0 or idle < 0:
        return None
    return max(0.0, min(100.0, 100.0 * (total - idle) / total))


def iostat_busy(text: str) -> float | None:
    """macOS: the busy percentage (100 - id) of the last row of `iostat -n 0 -c 2 -w N`, whose first row covers the
    time since boot and the second the window. None when the `id` column or a second row is missing."""
    rows = [line.split() for line in text.splitlines() if line.strip()]
    for index, header in enumerate(rows):
        if "id" in header and "us" in header:
            column = header.index("id")
            data = [row for row in rows[index + 1:] if len(row) == len(header)]
            if len(data) < 2:
                return None
            try:
                idle = float(data[-1][column])
            except ValueError:
                return None
            return max(0.0, min(100.0, 100.0 - idle))
    return None


def cpu_sample(window: float) -> tuple[float | None, str | None]:
    """(busy percentage over `window` seconds, why it is None): /proc/stat on Linux, iostat on macOS (whole
    seconds, at least 1); never raises."""
    try:
        if sys.platform.startswith("linux"):
            stat_file = Path("/proc/stat")
            before = stat_file.read_text()
            time.sleep(window)
            busy = proc_stat_busy(before, stat_file.read_text())
            return (busy, None) if busy is not None else (None, "/proc/stat had no usable cpu line")
        if sys.platform == "darwin":
            seconds = max(1, round(window))
            done = subprocess.run(["iostat", "-n", "0", "-c", "2", "-w", str(seconds)], capture_output=True,
                                  text=True, timeout=seconds + 10, check=False)
            busy = iostat_busy(done.stdout) if done.returncode == 0 else None
            return (busy, None) if busy is not None else (None, f"iostat gave no CPU row (exit {done.returncode})")
        return None, f"no CPU sampler on {sys.platform}"
    except (OSError, subprocess.SubprocessError) as error:
        return None, f"sampling failed: {error}"


def cpu_fields(sampler=None) -> dict:
    """The report's CPU fields: cpu_busy_pct (None when not sampled, cpu_note says why), the window, and the
    thresholds lane start applies with them (this machine's settings, as the lane budget is)."""
    window, window_note = bounded_setting("CPU_SAMPLE_S", CPU_SAMPLE_S, 0.0, CPU_SAMPLE_MAX_S)
    limit, limit_note = bounded_setting("MAX_CPU_PCT", MAX_CPU_PCT, 1.0, 100.0)
    rise, rise_note = bounded_setting("LOAD_RISE_PCT", LOAD_RISE_PCT, 0.0, 1000.0)
    busy, why = (None, f"{ENV_PREFIX}CPU_SAMPLE_S=0: sampling off") if window == 0 else (sampler or cpu_sample)(window)
    if sys.platform == "darwin" and window:
        window = float(max(1, round(window)))
    notes = [note for note in (why, window_note, limit_note, rise_note) if note]
    return {"cpu_busy_pct": None if busy is None else round(busy, 1), "cpu_sample_s": window,
            "cpu_max_pct": limit, "load_rise_pct": rise, **({"cpu_note": "; ".join(notes)} if notes else {})}


def number(value: object) -> float | None:
    return float(value) if isinstance(value, (int, float)) and not isinstance(value, bool) else None


def percent(value: float) -> str:
    return f"{value:.1f}".rstrip("0").rstrip(".")


def load_verdict(report: dict) -> tuple[str, list[str], str | None]:
    """lane start's load rule on a lane-heavy report (`load`, `cores` and the cpu_fields): (its text for the load
    line, the signals that refuse, the note of a fallback to the load-average rule or None).

    Measured: refused when cpu_busy_pct is at or above cpu_max_pct, or when the 1-minute load is above the cores and
    rising, above the 5-minute load by more than load_rise_pct percent (work starting that the sample does not show
    yet; without a 5-minute figure the load counts as rising). A high but flat or falling load with the CPU under the
    threshold is admitted. Not sampled (a failed or disabled sampler, an older lane-heavy): the load-average rule,
    refused when the 1-minute load is above the cores."""
    cores = int(report["cores"])
    loads = [float(value) for value in report["load"]]
    load = loads[0]
    busy = number(report.get("cpu_busy_pct"))
    if busy is None:
        why = report.get("cpu_note") or "its lane-heavy does not report it"
        return (f"{load:.1f} on {cores} cores", [f"load {load:.1f} is above {cores} cores"] if load > cores else [],
                f"CPU not sampled ({why}): the load-average rule")
    limit = number(report.get("cpu_max_pct")) or MAX_CPU_PCT
    rise = number(report.get("load_rise_pct"))
    rise = LOAD_RISE_PCT if rise is None else rise
    window = number(report.get("cpu_sample_s")) or CPU_SAMPLE_S
    if len(loads) > 1:
        rising = loads[0] > loads[1] * (1 + rise / 100)
        trend = f"5-min {loads[1]:.1f}, {'rising' if rising else 'not rising'}"
    else:
        rising, trend = True, "no 5-min load: counted as rising"
    over = []
    if busy >= limit:
        over.append(f"measured CPU {percent(busy)}% busy is at or above {percent(limit)}%")
    if load > cores and rising:
        over.append(f"load {load:.1f} is above {cores} cores and rising ({trend})")
    return (f"CPU {percent(busy)}% busy ({window:g} s sample), load {load:.1f} on {cores} cores ({trend})", over,
            None)


def alive(pid: object) -> bool:
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except (ProcessLookupError, OverflowError):  # OverflowError: a record's pid beyond the C int range
        return False
    except PermissionError:
        return True
    return True


def holder_pane() -> str | None:
    """The terminal a slot's holder runs in, as status and timeouts name it: the Herdr pane (HERDR_PANE_ID, which wins
    in a Herdr inside a Rex terminal), else the Rex block (REX_BLOCK)."""
    return os.environ.get("HERDR_PANE_ID") or os.environ.get("REX_BLOCK") or None


def git_project(start: str) -> str | None:
    """The name of the Git repository holding start, read from the files (no git process): the directory holding
    the common .git directory (a worktree's main repository), a bare repository's name without ".git" (from inside
    it or from a worktree of it); None outside one. Stops below GIT_CEILING_DIRECTORIES as git does (absolute
    entries only)."""
    ceilings = {os.path.realpath(entry) for entry in os.environ.get("GIT_CEILING_DIRECTORIES", "").split(os.pathsep)
                if entry and os.path.isabs(entry)}  # git ignores relative entries
    current = Path(os.path.realpath(start))
    while True:
        dot_git = current / ".git"
        with contextlib.suppress(OSError, UnicodeDecodeError):
            if dot_git.is_dir():
                return current.name or None
            if dot_git.is_file():
                text = dot_git.read_text().strip()
                if text.startswith("gitdir:"):
                    gitdir = (current / text.removeprefix("gitdir:").strip()).resolve()
                    common = gitdir
                    commondir = gitdir / "commondir"
                    if commondir.is_file():
                        common = (gitdir / commondir.read_text().strip()).resolve()
                    if common.name == ".git":
                        return common.parent.name or None
                    return common.name.removesuffix(".git") or None
            if (current / "HEAD").is_file() and (current / "objects").is_dir() and (current / "refs").is_dir():
                if current.name == ".git":  # inside /repo/.git itself
                    return current.parent.name or None
                return current.name.removesuffix(".git") or None  # a bare repository
        if current.parent == current or str(current.parent) in ceilings:
            return None
        current = current.parent


def describe(command: list[str]) -> dict:
    cwd = os.getcwd()
    try:
        lane = mux_shared.lane_caller()
    except Exception:  # noqa: BLE001 - a label is display only; it never stops the command
        lane = None
    return {"pid": os.getpid(), "pane": holder_pane(), "lane": lane or None, "project": git_project(cwd),
            "cwd": cwd, "command": shlex.join(command), "started": time.time()}


def try_lock(path: Path) -> int | None:
    """An fd holding the exclusive lock on path, or None when another process holds it."""
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    except OSError as error:
        raise HeavyError(f"cannot open the slot lock {path}: {error.strerror}{SANDBOX_HINT}") from None
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        os.close(fd)
        return None
    return fd


def elapsed(info: dict) -> int | None:
    started = info.get("started")
    return round(time.time() - started) if isinstance(started, (int, float)) else None


def slots(directory: Path) -> list[dict]:
    """Every slot up to the configured count plus any recorded above it (a different LANE_HEAVY_MAX).

    Observational: it reads the holders' records (slot-N.json, written by a holder once it has the lock and
    removed before it lets go) and never locks or removes anything, so `status` cannot make a command skip a
    free slot. A slot is busy while the process its record names lives; a record whose process is gone (killed
    by SIGKILL before its cleanup) is stale, and the slot's next holder replaces it. A holder between taking
    the lock and writing its record shows as free for that instant."""
    records: dict[int, dict] = {}
    for path in directory.glob("slot-*.json") if directory.is_dir() else []:
        with contextlib.suppress(ValueError):
            number = int(path.stem.removeprefix("slot-"))
            info = read_json(path)
            if info:  # gone or unreadable since the glob: nothing to report
                records[number] = info
    rows = []
    for slot in sorted(set(range(1, max_slots() + 1)) | set(records)):
        info = records.get(slot)
        if info is None:
            rows.append({"slot": slot, "busy": False})
            continue
        busy = alive(info.get("pid"))
        rows.append({**info, "slot": slot, "busy": busy, "elapsed_s": elapsed(info),
                     **({} if busy else {"stale": True})})
    return rows


def ticket(info: dict) -> int | None:
    """A marker's place in the queue (its "seq"), None for a marker without one (an older lane-heavy's)."""
    seq = info.get("seq")
    return seq if isinstance(seq, int) and not isinstance(seq, bool) else None


def queue_order(info: dict) -> tuple:
    """Sort key: arrival order (the ticket), markers without one after, by start time."""
    seq = ticket(info)
    started = info.get("started")
    return (seq is None, seq or 0, started if isinstance(started, (int, float)) else 0.0)


def waiters(directory: Path) -> tuple[list[dict], list[dict]]:
    """(live waiters, stale markers) in queue order: read only (no lock, so liveness is the PID's); markers of dead
    waiters are pruned by the next one (prune_waiting)."""
    live, stale = [], []
    infos = []
    for path in (directory / "waiting").glob("*.json") if (directory / "waiting").is_dir() else []:
        info = read_json(path)
        if info is not None:
            infos.append(info)
    for info in sorted(infos, key=queue_order):
        (live if alive(info.get("pid")) else stale).append({**info, "elapsed_s": elapsed(info)})
    return live, stale


def ticket_held(path: Path) -> bool:
    """Whether a live waiter still holds the flock on its ticket (the kernel drops it when the waiter dies, even by
    SIGKILL, and a recycled PID cannot hold it). Called under the queue lock only."""
    try:
        fd = os.open(path, os.O_RDONLY)
    except OSError:
        return False
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return True
    except OSError:
        return False
    finally:
        os.close(fd)
    return False


def prune_waiting(waiting: Path) -> list[dict]:
    """Remove the markers of waiters that died without their cleanup (SIGKILL); the waiting path owns them.
    The live tickets that remain, in queue order (this process's own excluded): the waiters ahead of a newcomer.

    A ticket (a marker with a "seq") is live while its waiter holds its flock; a marker without one (an older
    lane-heavy's, which polls outside the queue and so is never waited for) while its PID lives, so a recycled
    PID whose new process waits is alive, not removed."""
    live = []
    for path in waiting.glob("*.json"):
        info = read_json(path)
        if info is None or info.get("pid") == os.getpid():
            continue
        if ticket(info) is None:
            if alive(info.get("pid")):
                continue
        elif ticket_held(path):
            live.append(info)
            continue
        with contextlib.suppress(OSError):
            path.unlink()
    return sorted(live, key=queue_order)


@contextlib.contextmanager
def queue_lock(directory: Path):
    """Hold the queue lock (blocking; every holder keeps it a moment, and the kernel drops a dead one's)."""
    path = directory / QUEUE_LOCK
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    except OSError as error:
        raise HeavyError(f"cannot open the queue lock {path}: {error.strerror}{SANDBOX_HINT}") from None
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        os.close(fd)  # releases the lock


def take_turn(directory: Path, total: int, ahead: int) -> tuple[tuple[int, int] | None, int]:
    """(a slot and its locked fd when this command's turn has come, the number of busy slots seen).

    Its turn has come when the free slots outnumber the live waiters ahead of it: each of them takes one first.
    Called under the queue lock, so every queued lane-heavy decides in turn; the probed slots it does not keep are
    let go at once."""
    free: list[tuple[int, int]] = []
    busy = 0
    for slot in range(1, total + 1):
        fd = try_lock(directory / f"slot-{slot}.lock")
        if fd is None:
            busy += 1
            continue
        free.append((slot, fd))
        if len(free) > ahead:
            break
    held = free.pop(0) if len(free) > ahead else None
    for _slot, fd in free:
        os.close(fd)
    return held, busy


def write_ticket(marker: Path, info: dict) -> int:
    """Write the ticket atomically (a temporary file, then os.replace, no fsync) already holding its flock, so no
    queue reader ever sees it unheld; the fd keeps the lock until it is closed."""
    fd, scratch = tempfile.mkstemp(dir=marker.parent, prefix=f".{marker.name}.", suffix=".tmp")
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        data = memoryview(json.dumps(info).encode())
        while data:
            data = data[os.write(fd, data):]
        os.fchmod(fd, 0o644)
        os.replace(scratch, marker)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(scratch)
        os.close(fd)
        raise
    return fd


def duration(seconds: float | None) -> str:
    if seconds is None:
        return "?"
    seconds = int(seconds)
    hours, rest = divmod(seconds, 3600)
    return f"{hours}h{rest // 60:02d}m" if hours else f"{rest // 60}m{rest % 60:02d}s"


def holder_line(row: dict) -> str:
    command = row.get("command") or "?"
    command = command if len(command) <= 80 else command[:77] + "..."
    labels = "".join(f"{name} {value}  " for name in ("lane", "project")
                     if isinstance(value := row.get(name), str) and value)
    return (f"pid {row.get('pid', '?')}  {duration(row.get('elapsed_s'))}  {row.get('pane') or '-'}  "
            f"{labels}{row.get('cwd') or '?'}  {command}")


def run(argv: list[str]) -> int:
    wait_min = None
    while argv and argv[0].startswith("-"):
        option = argv.pop(0)
        if option == "--":
            break
        if option == "--wait-min" and argv:
            value = argv.pop(0)
        elif option.startswith("--wait-min="):
            value = option.split("=", 1)[1]
        else:
            raise HeavyError(f"unknown option {option}; usage: lane-heavy [--wait-min N] [--] <command>...")
        try:
            wait_min = float(value)
        except ValueError:
            raise HeavyError(f"--wait-min {value!r} is not a number") from None
        if wait_min < 0:
            raise HeavyError("--wait-min must be at least 0")
    if not argv:
        raise HeavyError("no command; usage: lane-heavy [--wait-min N] [--] <command>...")
    if wait_min is None:
        wait_min = env_number("WAIT_MIN", 30, minimum=0)
    poll = env_number("POLL_S", 2, minimum=0.01)
    niceness = int(env_number("NICE", 10, minimum=0, integer=True))
    held = os.environ.get(SLOT_ENV)
    if held:  # already inside a slot: its LANE_HEAVY_THREADS stays (set when an older lane-heavy left it out)
        threads = os.environ.get(THREADS_ENV) or str(max(1, cores() // max_slots()))
        return execute(argv, None, held, 0, None, threads)
    total = max_slots()
    threads = str(max(1, cores() // total))
    directory = slot_dir(create=True)
    waiting = directory / "waiting"
    marker = waiting / f"{os.getpid()}.json"
    ticket_fd: int | None = None
    seq = 0
    try:
        with queue_lock(directory):
            queue = prune_waiting(waiting) if waiting.is_dir() else []
            held, busy = take_turn(directory, total, len(queue))
            if held is None and wait_min > 0:  # 0 tries once: no ticket, no notice, no wait
                waiting.mkdir(exist_ok=True, mode=0o700)
                seq = max((ticket(info) or 0 for info in queue), default=0) + 1
                ticket_fd = write_ticket(marker, {**describe(argv), "seq": seq})
    except OSError as error:
        raise HeavyError(f"cannot write in the slot directory {directory}: {error.strerror}{SANDBOX_HINT}") from None
    ahead = len(queue)
    if held is None and wait_min > 0:
        shown = False
        try:  # from the moment the ticket is held: a broken stderr or Ctrl-C below still leaves nothing behind
            queued = f", {ahead} waiting ahead" if ahead else ""
            print(f"lane-heavy: no free slot ({busy} busy{queued}); waiting up to {wait_min:g} min for one, first "
                  f"come, first served (lane-heavy status shows who holds them)", file=sys.stderr, flush=True)
            deadline = time.monotonic() + wait_min * 60
            shown = True
            show_queued(f"heavy: queued ({total} slots busy)")
            try:
                while held is None and time.monotonic() < deadline:
                    time.sleep(min(poll, max(0.0, deadline - time.monotonic())))
                    with queue_lock(directory):
                        ahead = sum(1 for info in prune_waiting(waiting) if (ticket(info) or 0) < seq)
                        # with as many waiters ahead as slots its turn cannot have come: no slot probing
                        held = take_turn(directory, total, ahead)[0] if ahead < total else None
                        if held is not None:  # leave the queue while still deciding, so the next waiter counts right
                            with contextlib.suppress(OSError):
                                marker.unlink()
            except OSError as error:
                raise HeavyError(f"cannot use the slot directory {directory}: {error.strerror}{SANDBOX_HINT}") from None
        finally:
            with contextlib.suppress(OSError):
                marker.unlink()
            if ticket_fd is not None:
                os.close(ticket_fd)  # after the unlink: a ticket on disk is never unheld while its waiter lives
            if shown:
                show_queued(None)
    if held is None:
        rows = [row for row in slots(directory) if row["busy"]]
        holders = "".join(f"\n  slot {row['slot']}: {holder_line(row)}" for row in rows)
        queued = f", {ahead} waiting ahead" if ahead else ""
        print(f"lane-heavy: no free slot after {wait_min:g} min ({len(rows)} busy{queued}); the command did not "
              f"run: {shlex.join(argv)}{holders}\nRetry later, wait longer (--wait-min N, LANE_HEAVY_WAIT_MIN) "
              f"or check who holds them: lane-heavy status", file=sys.stderr)
        return EX_TEMPFAIL
    slot, fd = held
    info = directory / f"slot-{slot}.json"
    try:
        write_json(info, describe(argv), fsync=False)
    except OSError as error:
        os.close(fd)
        raise HeavyError(f"cannot write in the slot directory {directory}: {error.strerror}{SANDBOX_HINT}") from None
    try:
        return execute(argv, fd, str(slot), niceness, info, threads)
    finally:
        with contextlib.suppress(OSError):
            info.unlink()
        with contextlib.suppress(OSError):
            os.close(fd)  # releases the slot


def rex_queued(title: str | None) -> None:
    """Show (or clear) the slot wait on this Rex block: an OSC 7501 child record (id lane-heavy-<pid>, so the
    harness's own root record stays) written to the block's terminal (mux_shared.notice_terminal, a terminal device
    this user owns); display only, silent on any failure."""
    if os.environ.get("HERDR_ENV") == "1" or not os.environ.get("REX_BLOCK"):
        return
    path = mux_shared.notice_terminal()
    if not path or not path.startswith("/dev/"):
        return
    pairs = [f"state={'working' if title else 'clear'}"]
    if title:
        pairs.append("app=lane-heavy")
    pairs.append(f"id=lane-heavy-{os.getpid()}")
    if title:
        pairs.append("msg=" + base64.b64encode(title.encode()).decode())
    sequence = f"\x1b]7501;{':'.join(pairs)}\x1b\\".encode()
    with contextlib.suppress(OSError):
        seen = os.lstat(path)
        if not stat.S_ISCHR(seen.st_mode):
            return
        fd = os.open(path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
        try:
            opened = os.fstat(fd)
            if os.isatty(fd) and opened.st_uid == os.getuid() and opened.st_rdev == seen.st_rdev:
                mux_shared.write_all(fd, sequence)
        finally:
            os.close(fd)


def show_queued(title: str | None) -> None:
    """Show (or clear) the slot wait on this Herdr pane, or on this Rex block (rex_queued); display only, silent on
    any failure."""
    rex_queued(title)
    pane = os.environ.get("HERDR_PANE_ID")
    if not pane or not os.environ.get("HERDR_SOCKET_PATH"):
        return
    change = (["--title", title, "--state-label", "working=heavy: queued"] if title
              else ["--clear-title", "--clear-state-labels"])
    with contextlib.suppress(OSError, subprocess.SubprocessError):
        subprocess.run([os.environ.get("HERDR_BIN_PATH") or "herdr", "pane", "report-metadata", pane,
                        "--source", "lane-heavy", *change], capture_output=True, timeout=5)


def execute(argv: list[str], fd: int | None, slot: str, niceness: int, info: Path | None, threads: str) -> int:
    if niceness:
        with contextlib.suppress(OSError):
            os.nice(niceness)
    child: subprocess.Popen[bytes] | None = None
    pending: list[int] = []

    def forward(signum: int, _frame: object) -> None:
        if child is None:
            pending.append(signum)
            return
        with contextlib.suppress(ProcessLookupError):
            child.send_signal(signum)

    for signum in (signal.SIGTERM, signal.SIGHUP):
        signal.signal(signum, forward)
    for signum in (signal.SIGINT, signal.SIGQUIT):  # the terminal sends these to the command too
        signal.signal(signum, lambda *_: None)
    if pending:  # stopped before the command started
        return 128 + pending[0]
    try:
        child = subprocess.Popen(argv, env={**os.environ, SLOT_ENV: slot, THREADS_ENV: threads})
    except FileNotFoundError:
        print(f"lane-heavy: {argv[0]}: command not found", file=sys.stderr)
        return 127
    except OSError as error:
        print(f"lane-heavy: {argv[0]}: {error.strerror}", file=sys.stderr)
        return 126
    for signum in pending:  # arrived while it was starting
        forward(signum, None)
    code = child.wait()
    if code >= 0:
        return code
    if fd is not None and info is not None:  # release the slot before dying the way the command died
        with contextlib.suppress(OSError):
            info.unlink()  # while still holding the lock, so a new holder's record is never removed
        os.close(fd)
    if -code in CRASH_SIGNALS:  # the command's crash is reported; lane-heavy does not crash too
        return 128 - code
    signal.signal(-code, signal.SIG_DFL)
    os.kill(os.getpid(), -code)
    return 128 - code


def mount_point(path: Path) -> Path:
    with contextlib.suppress(OSError, subprocess.SubprocessError, IndexError):
        result = subprocess.run(["df", "-P", str(path)], capture_output=True, text=True, timeout=10)
        if result.returncode == 0:
            return Path(result.stdout.splitlines()[1].split(None, 5)[5])
    path = path.resolve()
    while not os.path.ismount(path) and path != path.parent:
        path = path.parent
    return path


def spotlight(path: Path) -> dict | None:
    """Spotlight indexing state of the volume holding path ({volume, indexing: on|off|unknown}), macOS only."""
    if sys.platform != "darwin":
        return None
    volume = mount_point(path)
    try:
        result = subprocess.run(["mdutil", "-s", str(volume)], capture_output=True, text=True, timeout=20)
        text = (result.stdout + result.stderr).strip()
    except (OSError, subprocess.SubprocessError) as error:
        text = str(error)
    lowered = text.lower()
    indexing = "on" if "indexing enabled" in lowered else "off" if "disabled" in lowered else "unknown"
    return {"volume": str(volume), "indexing": indexing, "detail": text.splitlines()[-1].strip() if text else ""}


def doctor(paths: list[str]) -> int:
    if sys.platform != "darwin":
        print("lane-heavy doctor: not macOS; no Spotlight to check")
        return 0
    warned = 0
    seen = set()
    for raw in paths or [os.getcwd()]:
        state = spotlight(Path(raw).expanduser())
        assert state is not None
        volume = state["volume"]
        if volume in seen:
            continue
        seen.add(volume)
        if state["indexing"] == "off":
            print(f"ok: Spotlight indexing is off for {volume}")
        elif state["indexing"] == "unknown":
            print(f"unknown: cannot tell Spotlight indexing for {volume} ({state['detail'] or 'no output'})")
        elif volume in SYSTEM_VOLUMES:
            warned = 1
            print(f"warning: Spotlight indexes {volume}, the system volume holding {raw}.\n"
                  f"  Every new worktree is indexed in full (mds, mdworker, fseventsd: about 2-2.5 cores with\n"
                  f"  14 lanes). Turning indexing off here disables Spotlight for the whole Mac, so instead add\n"
                  f"  the source folder in System Settings > Spotlight > Search Privacy, or keep worktrees on a\n"
                  f"  dedicated volume. lane-heavy changes nothing.")
        else:
            warned = 1
            print(f"warning: Spotlight indexes {volume}, the volume holding {raw}.\n"
                  f"  Every new worktree is indexed in full (mds, mdworker, fseventsd: about 2-2.5 cores with\n"
                  f"  14 lanes). To turn indexing off and drop the existing index, run yourself:\n"
                  f"    sudo mdutil -i off {shlex.quote(volume)}\n"
                  f"    sudo mdutil -X {shlex.quote(volume)}\n"
                  f"  Undo: sudo mdutil -i on {shlex.quote(volume)} (it reindexes). lane-heavy never runs these.")
    return warned


def live_count() -> dict | None:
    """This machine's live lanes, their live coordinators and the lanes mirrored here (mux_lane.admission, what
    `lane start` counts against the lane budget); None when the lane engine is not beside this file."""
    try:
        from mux_lane.admission import report_fields
    except ImportError:
        return None
    return report_fields()


def status_report(*, live: bool = False, cpu: bool = False, sampler=None) -> dict:
    """In-process slot, waiter, load and lane-budget report (no Spotlight / df / mdutil calls); `live` adds the
    live count (live_count: asks this machine's multiplexers), `cpu` the measured CPU use (cpu_fields: takes the
    sampling window, about 1 s; `sampler` stands in for cpu_sample in tests)."""
    directory, source = slot_dir(create=False), state_dir()[1]
    rows, (queue, stale_queue) = slots(directory), waiters(directory)
    load = list(os.getloadavg())
    budget, budget_source, budget_note = lane_budget_info()
    return {"dir": str(directory), "dir_source": source, "max": max_slots(), "slots": rows, "waiting": queue,
            "stale_waiting": stale_queue,
            "load": [round(value, 2) for value in load], "cores": cores(), "lane_budget": budget,
            "lane_budget_source": budget_source, **({"lane_budget_note": budget_note} if budget_note else {}),
            **(cpu_fields(sampler) if cpu else {}), **({"live": live_count()} if live else {}), "spotlight": None}


def status(as_json: bool) -> int:
    report = status_report(live=True, cpu=True)
    if as_json:
        print(json.dumps(report, indent=2))
        return 0
    rows = report["slots"]
    queue = report["waiting"]
    stale_queue = report["stale_waiting"]
    load = report["load"]
    directory = report["dir"]
    source = report["dir_source"]
    budget_source = report["lane_budget_source"]
    budget_note = report.get("lane_budget_note")
    busy = [row for row in rows if row["busy"]]
    print(f"slots: {len(busy)}/{report['max']} busy")
    print(f"dir: {directory} ({f'from {source}' if source != 'default' else 'default; TMPDIR is ignored'})")
    for row in rows:
        state = holder_line(row) if row["busy"] else "free"
        if row.get("stale"):
            state = f"free (stale record of exited pid {row.get('pid', '?')}; its next holder replaces it)"
        print(f"  slot {row['slot']}  {state}")
    if queue:
        print(f"waiting: {len(queue)}")
        for row in queue:
            print(f"  {holder_line(row)}")
    if stale_queue:
        print(f"stale: {len(stale_queue)} waiting marker(s) of exited processes (the next command that waits "
              f"removes them)")
    origin = f"from {budget_source}" if budget_source == LANE_BUDGET_SOURCE else "cores / 1.5"
    print(f"load: {load[0]:.1f} {load[1]:.1f} {load[2]:.1f} (1/5/15 min) on {report['cores']} cores; "
          f"setup budget about {report['lane_budget']} lanes ({origin})")
    _, over, fallback = load_verdict(report)
    busy = report["cpu_busy_pct"]
    rule = ("lane start uses the load-average rule (the 1-minute load above the cores)" if fallback else
            f"lane start refuses at {percent(report['cpu_max_pct'])}% busy, or at a 1-minute load above the cores "
            f"that rises over the 5-minute load by more than {percent(report['load_rise_pct'])}%")
    measured = (f"not sampled ({report.get('cpu_note')})" if busy is None
                else f"{percent(busy)}% busy ({report['cpu_sample_s']:g} s sample)")
    print(f"cpu: {measured}; {rule}" + (f"; open no new lane: {'; '.join(over)}" if over else ""))
    if budget_note:
        print(f"lane budget: {budget_note}")
    counted = report.get("live")
    if isinstance(counted, dict):
        total = counted["lanes"] + counted["coordinators"] + counted["mirrors"]
        print(f"live: {counted['lanes']} lane(s) + {counted['coordinators']} coordinator(s) + {counted['mirrors']} "
              f"mirrored lane(s) = {total} against the lane budget {report['lane_budget']} (what lane start counts)")
    else:
        print("live: not counted (the lane engine is unavailable here; a multiplexer that cannot be asked counts "
              "no live pane)")
    return 0


def main(argv: list[str] | None = None) -> int:
    args = list(sys.argv[1:] if argv is None else argv)
    try:
        if args[:1] in (["-h"], ["--help"]) or not args:
            print(__doc__.strip())
            return 0 if args else EX_USAGE
        if args[0] == "status":
            extra = set(args[1:]) - {"--json"}
            if extra:
                raise HeavyError(f"status takes only --json, not {' '.join(sorted(extra))}")
            return status("--json" in args[1:])
        if args[0] == "doctor":
            return doctor(args[1:])
        return run(args)
    except HeavyError as error:
        print(f"lane-heavy: {error}", file=sys.stderr)
        return EX_USAGE
