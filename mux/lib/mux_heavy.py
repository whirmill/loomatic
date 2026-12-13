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
--wait-min minutes (LANE_HEAVY_WAIT_MIN, default 30; 0 tries once). When the
wait expires the command does not run: lane-heavy names the holders and exits
75 (EX_TEMPFAIL). While it waits, the Herdr pane it runs in (HERDR_PANE_ID)
shows "heavy: queued" in the sidebar (`herdr pane report-metadata`), and a Rex
block (REX_BLOCK) shows it as an OSC 7501 child record (lane-heavy-<pid>) on
its terminal; display only, best effort, cleared when it gets a slot or gives
up.

`status` lists busy slots (slot, PID, its Herdr pane or Rex block, cwd, command, time held), the
commands waiting for one, the load average against the core count, the setup
lane budget (about cores / 1.5 lanes while lanes install and typecheck) and the
live count `lane start` holds against it (--json: "live"): this machine's live
lanes (starts in flight included), their distinct live coordinators and the
lanes mirrored here from other machines, on Rex and Herdr alike. It only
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

A command run in a slot gets LANE_HEAVY_SLOT (worktrunk's hydrate script reads it).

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
import os
import shlex
import signal
import stat
import subprocess
import sys
import time
from pathlib import Path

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


def describe(command: list[str]) -> dict:
    return {"pid": os.getpid(), "pane": holder_pane(), "cwd": os.getcwd(),
            "command": shlex.join(command), "started": time.time()}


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


def acquire(directory: Path, total: int) -> tuple[int, int] | None:
    for slot in range(1, total + 1):
        fd = try_lock(directory / f"slot-{slot}.lock")
        if fd is not None:
            return slot, fd
    return None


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


def waiters(directory: Path) -> tuple[list[dict], list[dict]]:
    """(live waiters, stale markers): read only; markers of dead waiters are pruned by the next one (prune_waiting)."""
    live, stale = [], []
    for path in sorted((directory / "waiting").glob("*.json")) if (directory / "waiting").is_dir() else []:
        info = read_json(path)
        if info is None:
            continue
        (live if alive(info.get("pid")) else stale).append({**info, "elapsed_s": elapsed(info)})
    return live, stale


def prune_waiting(waiting: Path) -> None:
    """Remove the markers of waiters that died without their cleanup (SIGKILL); the waiting path owns them.

    A marker is named after its writer's PID, so a recycled PID whose new process waits is alive, not removed."""
    for path in waiting.glob("*.json"):
        info = read_json(path) or {}
        if info.get("pid") != os.getpid() and not alive(info.get("pid")):
            with contextlib.suppress(OSError):
                path.unlink()


def duration(seconds: float | None) -> str:
    if seconds is None:
        return "?"
    seconds = int(seconds)
    hours, rest = divmod(seconds, 3600)
    return f"{hours}h{rest // 60:02d}m" if hours else f"{rest // 60}m{rest % 60:02d}s"


def holder_line(row: dict) -> str:
    command = row.get("command") or "?"
    command = command if len(command) <= 80 else command[:77] + "..."
    return (f"pid {row.get('pid', '?')}  {duration(row.get('elapsed_s'))}  {row.get('pane') or '-'}  "
            f"{row.get('cwd') or '?'}  {command}")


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
    if held:
        return execute(argv, None, held, 0, None)  # already inside a slot
    total = max_slots()
    directory = slot_dir(create=True)
    held = acquire(directory, total)
    if held is None:
        waiting = directory / "waiting"
        marker = waiting / f"{os.getpid()}.json"
        try:
            waiting.mkdir(exist_ok=True, mode=0o700)
            prune_waiting(waiting)
            write_json(marker, describe(argv), fsync=False)
        except OSError as error:
            raise HeavyError(f"cannot write in the slot directory {directory}: {error.strerror}{SANDBOX_HINT}") from None
        print(f"lane-heavy: no free slot ({total} busy); waiting up to {wait_min:g} min for one "
              f"(lane-heavy status shows who holds them)", file=sys.stderr, flush=True)
        deadline = time.monotonic() + wait_min * 60
        show_queued(f"heavy: queued ({total} slots busy)")
        try:
            while held is None and time.monotonic() < deadline:
                time.sleep(min(poll, max(0.0, deadline - time.monotonic())))
                held = acquire(directory, total)
        finally:
            with contextlib.suppress(OSError):
                marker.unlink()
            show_queued(None)
        if held is None:
            busy = [row for row in slots(directory) if row["busy"]]
            holders = "".join(f"\n  slot {row['slot']}: {holder_line(row)}" for row in busy)
            print(f"lane-heavy: no free slot after {wait_min:g} min ({total} busy); the command did not run: "
                  f"{shlex.join(argv)}{holders}\nRetry later, wait longer (--wait-min N, LANE_HEAVY_WAIT_MIN) "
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
        return execute(argv, fd, str(slot), niceness, info)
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
    try:
        import mux_shared
    except ImportError:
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


def execute(argv: list[str], fd: int | None, slot: str, niceness: int, info: Path | None) -> int:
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
        child = subprocess.Popen(argv, env={**os.environ, SLOT_ENV: slot})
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


def status_report(*, live: bool = False) -> dict:
    """In-process slot, waiter, load and lane-budget report (no Spotlight / df / mdutil calls); `live` adds the
    live count (live_count: asks this machine's multiplexers)."""
    directory, source = slot_dir(create=False), state_dir()[1]
    rows, (queue, stale_queue) = slots(directory), waiters(directory)
    load = list(os.getloadavg())
    budget, budget_source, budget_note = lane_budget_info()
    return {"dir": str(directory), "dir_source": source, "max": max_slots(), "slots": rows, "waiting": queue,
            "stale_waiting": stale_queue,
            "load": [round(value, 2) for value in load], "cores": cores(), "lane_budget": budget,
            "lane_budget_source": budget_source, **({"lane_budget_note": budget_note} if budget_note else {}),
            **({"live": live_count()} if live else {}), "spotlight": None}


def status(as_json: bool) -> int:
    report = status_report(live=True)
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
    over = "  over the core count: open no new lane" if load[0] > report["cores"] else ""
    origin = f"from {budget_source}" if budget_source == LANE_BUDGET_SOURCE else "cores / 1.5"
    print(f"load: {load[0]:.1f} {load[1]:.1f} {load[2]:.1f} (1/5/15 min) on {report['cores']} cores; "
          f"setup budget about {report['lane_budget']} lanes ({origin}){over}")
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
