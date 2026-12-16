"""mux-job's provider-neutral core: records, the runner, wait, status, log, stop, clean, prune (docs/mux.md, mux-job).

It runs over a provider (mux_provider.Provider: Rex or Herdr), the one interface to the multiplexer: the job's
window or tab is the provider's open_pane (labeled job-<name>), checked with locate and pane_alive, closed with
close_pane; the runner reports with sidebar_status and notify, and a native difference is a capability (Rex's
program status in the sidebar: there an end notifies only with --notify, elsewhere always). Everything else is here,
the same on both: the CLI and its subcommands, the state layout
(${XDG_STATE_HOME:-~/.local/state}/mux-job/<backend>/, 0700: <name>.json, <name>.log, <name>.result), the
result file (`RESULT: done` / `RESULT: BLOCKED exit N`), auto-close at the end (failed jobs too, after the
error report), the stop and teardown rules, the owner each record keeps (lane, generation, pane), the
lane-scoped clean and overwrite guard, the expiry (prune), and the lane-guard behaviour (a job is not a lane).
The entry modules (mux_rex/job.py, mux_herdr/job.py: herdr-job) run JobCore(<their provider>, doc, runner file)
.main(argv), so the provider is the core's own, never a module global; the job's runner is that entry module run as
a file, and reads its command from the record.
"""
from __future__ import annotations

import argparse
import calendar
import contextlib
import fcntl
import json
import os
import re
import secrets
import select
import signal
import struct
import subprocess
import sys
import termios
import time
from pathlib import Path
from typing import Any, ClassVar

import mux_provider
import mux_shared
from mux_provider import Provider
from mux_shared import Capability

PROG = "mux-job"
SOURCE = "loomatic:mux-job"  # who reports a job's status (Rex's program status app: mux-job)
NAME = re.compile(r"[a-z][a-z0-9-]{0,27}")
# STOP_S: SIGTERM's grace before SIGKILL; KILL_S: how long `stop` then waits for the group to go; STOP_RECORD_S: how
# long it waits after the close for the runner to record the end.
KNOBS = {"STOP_S": 10.0, "KILL_S": 5.0, "STOP_RECORD_S": 3.0, "POLL_S": 1.0, "LOG_MAX_BYTES": 64.0 * 1024 * 1024,
         "CLOSE_DELAY_S": 0.5,
         # prune: done jobs expire after PRUNE_DONE_H hours, failed/stopped/gone after PRUNE_FAILED_D days; past
         # PRUNE_MAX_JOBS records or PRUNE_MAX_BYTES of files the oldest finished go first, done before the others.
         "PRUNE_DONE_H": 24.0, "PRUNE_FAILED_D": 7.0, "PRUNE_MAX_JOBS": 100.0, "PRUNE_MAX_BYTES": 1024.0 ** 3}
PRUNE_EVERY_S = 3600  # the automatic prune (run, clean) runs at most this often
RESULT_LINES = 20  # output lines the result file keeps
COALESCE_S = 1.0  # `wait`: other jobs finishing this soon after the first are reported with it
EVENT_BACKSTOP_S = 5.0  # `wait` with events: check the records at least this often anyway
FINAL = ("done", "failed", "stopped", "gone")
CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
ASYNC_REFUSAL = ("refused: this runs as `... &` inside a compound shell command (SIGINT and SIGQUIT are ignored, as "
                 "a shell starts an asynchronous list), so its outcome would wake nobody: the harness wakes on the "
                 "exit of the command it runs, not of a job inside it. Run one wait per command, never `a & b & "
                 "wait`: in Claude Code one run_in_background command. (LANE_ASYNC_OK=1 "
                 "skips this check.)")

Record = dict[str, Any]


class JobError(Exception):
    def __init__(self, message: str, status: int | None = None) -> None:
        super().__init__(message)
        self.status = status


def job_error(message: str, code: str | None = None) -> JobError:
    """The provider's error factory: a JobError with the multiplexer's code (mux_provider.code_of)."""
    error = JobError(message)
    error.code = code  # type: ignore[attr-defined]
    return error


def provider(name: str) -> Provider:
    """mux-job's provider `name` (its seam: MUX_JOB_REX, MUX_JOB_HERDR), raising JobError."""
    return mux_provider.provider(name, "mux-job", job_error)


STAT_POLL_S = mux_shared.WATCH_POLL_S  # Linux (and forced stat-poll) interval for watching local state files
WAIT_STAT_POLL_ENV = "MUX_JOB_WAIT_STAT_POLL"  # set to "1" to force stat-poll mode (e.g. testing on macOS)


class EventStream:
    """A wake-up for `wait`: next() is True on an event about one of the keys (the
    jobs' window or pane IDs), False at the timeout, None once the stream ended."""

    OPEN: ClassVar[list[EventStream]] = []  # the streams a signal ending the wait must close (os._exit skips `finally`)
    needs_keys: ClassVar[bool] = True  # False when the watcher tracks local state files directly

    def next(self, keys: set[str], timeout: float) -> bool | None:
        raise NotImplementedError

    def close(self, grace: float = 5) -> None:
        raise NotImplementedError


class StateFileWatcher(EventStream):
    """Watch mux-job's local state files, with no multiplexer connection (`rex events`, Herdr's event bus): the
    jobs' records (<name>.json) through mux_shared.FileWatcher.

    On macOS/BSD (when select.kqueue is available and MUX_JOB_WAIT_STAT_POLL != "1") kqueue on the state directory
    (an atomic os.replace() of a record wakes at once) and on each record itself; on Linux (or when stat-poll is
    forced, or kqueue cannot open) stat() of the records every STAT_POLL_S (0.25 s)."""

    needs_keys = False

    def __init__(self, directory: Path, names: list[str], *, force_poll: bool | None = None) -> None:
        self.directory = directory
        self.paths = [directory / f"{name}.json" for name in names]
        use_poll = (os.environ.get(WAIT_STAT_POLL_ENV) == "1") if force_poll is None else force_poll
        self._watch = mux_shared.FileWatcher(self.paths, poll=use_poll)
        EventStream.OPEN.append(self)

    @property
    def mode(self) -> str:
        return self._watch.mode

    def next(self, keys: set[str], timeout: float) -> bool | None:
        return self._watch.next(timeout)

    def close(self, grace: float = 5) -> None:
        with contextlib.suppress(ValueError):
            EventStream.OPEN.remove(self)
        self._watch.close()


# Knobs: MUX_JOB_* on both providers ---------------------------------------------------------

KNOB_PREFIX = "MUX_JOB_"


def knob(name: str) -> float:
    value = os.environ.get(f"{KNOB_PREFIX}{name}")
    if value:
        try:
            return float(value)
        except ValueError:
            raise JobError(f"{KNOB_PREFIX}{name}={value!r} is not a number") from None
    return KNOBS[name]


def switch(name: str) -> str | None:
    """A non-numeric setting, e.g. AUTO_PRUNE."""
    return os.environ.get(f"{KNOB_PREFIX}{name}") or None


def knob_env() -> dict[str, str]:
    """The knobs set here, for the runner's environment."""
    return {f"{KNOB_PREFIX}{name}": f"{knob(name):g}" for name in KNOBS if os.environ.get(f"{KNOB_PREFIX}{name}")}


def runner_env() -> dict[str, str]:
    """What the runner's environment needs from here: the state directory and the knobs set."""
    env = {"XDG_STATE_HOME": os.environ["XDG_STATE_HOME"]} if os.environ.get("XDG_STATE_HOME") else {}
    return {**env, **knob_env()}


def label_of(name: object) -> str:
    """The job's window or tab (and pane) label."""
    return f"job-{name}"


def clock(at: float) -> str:
    return time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(at))


def hhmmss(at: float | None = None) -> str:
    return time.strftime("%H:%M:%S", time.localtime(at))


pid_alive = mux_shared.pid_alive


LSTART_FORMAT = "%a %b %d %H:%M:%S %Y"  # `ps -o lstart=` in the C locale
LSTART_TOLERANCE_S = 2  # `lstart` has whole seconds; a boot-time correction moves it a little
_STARTED: dict[int, str] = {}


def pid_started(pid: Any) -> str:
    """When the live process `pid` started, as `ps -o lstart=` prints it in the C locale and UTC (the form a Rex
    service record keeps), or "" when it is gone or ps cannot tell. Cached for this process's life: a PID's start
    time changes only when the PID is reused."""
    if not pid_alive(pid):
        return ""
    if pid not in _STARTED:
        started = ""
        with contextlib.suppress(OSError, subprocess.SubprocessError):
            done = subprocess.run(["ps", "-o", "lstart=", "-p", str(pid)], capture_output=True, text=True,
                                  timeout=5, check=False, env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})
            if done.returncode == 0:
                started = done.stdout.strip()
        _STARTED[pid] = started
    return _STARTED[pid]


def parse_lstart(value: Any) -> int | None:
    if not isinstance(value, str) or not value.strip():
        return None
    try:
        return calendar.timegm(time.strptime(value.strip(), LSTART_FORMAT))
    except ValueError:
        return None


def runner_alive(data: Record, *, identity: bool = True) -> bool:
    """Whether the recorded runner still runs and is still the same process: a PID reused after a reboot or a
    killed runner (another start time) is not this job's runner, so the job is gone and its recorded process
    group is never signalled. A record without the runner's start time (one an older mux-job wrote) trusts the
    PID, as before. identity=False checks the PID only, without the `ps` that reads its start time (wait spawns
    no process)."""
    runner = data.get("runner_pid")
    if not pid_alive(runner):
        return False
    recorded = data.get("runner_started")
    if not identity:
        return True
    if not isinstance(recorded, str) or not recorded.strip():
        return True
    now_ts = parse_lstart(pid_started(runner))
    if now_ts is None:  # ps could not tell: trust the PID, as before
        return True
    recorded_ts = parse_lstart(recorded)
    return recorded_ts is not None and abs(now_ts - recorded_ts) <= LSTART_TOLERANCE_S


# Titles and messages: the program and at most one subcommand -------------------------------

PROGRAM_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._+-]{0,31}")
SUBCOMMAND = re.compile(r"[a-z][a-z0-9-]{0,23}")
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*=")
# Programs whose first positional word is a subcommand, not data, a URL or a credential
# (pi-packages/pi-loomatic-core/activity.ts keeps the same list; its test/test_pi_herdr_status.mjs checks it).
SUBCOMMAND_PROGRAMS = frozenset("""
agent-memory apk apt apt-get asdf aws az bazel brew bun cargo cmake colima conda deno direnv dnf docker doctl
dotnet dpkg engram flatpak fly flyctl forge-task gcloud gh git glab go gradle gsutil hatch hcloud helm herdr
herdr-job herdr-service hg jj journalctl just kubectl kustomize lane launchctl limactl make mamba mise mux-job
mux-layout mux-service mvn nerdctl netlify next nix npm nx openssl orb orbctl packer pacman pdm pi-memory pip pip3 pipx
playwright pnpm podman poetry prisma pulumi railway rex ruff rustup service snap supabase svn swift systemctl
tailscale terraform tmux tofu turbo uv vagrant vastai vercel vite wrangler wt yarn yum zellij zig
""".split())
# Wrappers looked through (with the options that take a value).
WRAPPERS = {"env": {"-u", "--unset", "-C", "--chdir", "-S"}, "lane-heavy": {"--wait-min"},
            "nice": {"-n"}, "nohup": set(), "time": set(), "caffeinate": {"-w", "-t"},
            "unbuffer": set(), "stdbuf": {"-i", "-o", "-e"}, "timeout": {"-s", "-k", "--signal", "--kill-after"},
            "gtimeout": {"-s", "-k", "--signal", "--kill-after"}, "exec": {"-a"}, "command": set(), "safe-run": {"--rw"}}


def summarize(command: list[str]) -> str:
    """`program subcommand` (subcommand only for SUBCOMMAND_PROGRAMS), `program`, or `command`."""
    index = 0
    while index < len(command):
        word = command[index]
        name = os.path.basename(word)
        if ASSIGNMENT.match(word):
            index += 1
            continue
        if name not in WRAPPERS:
            break
        rest = command[index + 1:]
        if name == "safe-run" and "--" in rest:
            index += rest.index("--") + 2
            continue
        index += 1
        while index < len(command) and (command[index].startswith("-") or ASSIGNMENT.match(command[index])):
            if command[index] == "--":
                index += 1
                break
            index += 2 if command[index] in WRAPPERS[name] else 1
        if name in ("timeout", "gtimeout"):
            index += 1  # the duration
    if index >= len(command):
        return "command"
    program = os.path.basename(command[index])
    if not PROGRAM_NAME.fullmatch(program) or "://" in command[index]:
        return "command"
    following = command[index + 1] if index + 1 < len(command) else ""
    if program in SUBCOMMAND_PROGRAMS and SUBCOMMAND.fullmatch(following):
        return f"{program} {following}"
    return program


# Records and files --------------------------------------------------------------------------

class Store:
    """A provider's records and files: ${XDG_STATE_HOME:-~/.local/state}/mux-job/<provider>/ (0700)."""

    def __init__(self, backend: str) -> None:
        self.backend = backend

    def state_dir(self) -> Path:
        return mux_shared.state_home() / "mux-job" / self.backend

    def private_dir(self) -> Path:
        directory = self.state_dir()
        directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        if directory.stat().st_mode & 0o077:
            directory.chmod(0o700)
        return directory

    def path_of(self, name: str, suffix: str) -> Path:
        return self.state_dir() / f"{name}{suffix}"

    def read_record(self, name: str) -> Record | None:
        return mux_shared.read_json(self.path_of(name, ".json"))

    def write_private(self, path: Path, text: str) -> None:
        """A record or result, 0600, replaced atomically (no fsync: a job's state is runtime state)."""
        self.private_dir()
        mux_shared.write_private(path, text, fsync=False)

    def write_record(self, name: str, data: Record) -> None:
        self.write_private(self.path_of(name, ".json"), json.dumps(data, indent=2, sort_keys=True) + "\n")

    @contextlib.contextmanager
    def locked(self):
        """One lock for every read-modify-write of the records (run, stop, clean, the runner)."""
        fd = os.open(self.private_dir() / ".lock", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        with os.fdopen(fd, "a") as handle:
            fcntl.flock(handle, fcntl.LOCK_EX)
            yield

    def update(self, name: str, token: str, **changes: Any) -> Record | None:
        """Apply changes (None removes a key) to this token's record; None when it is not this token's."""
        with self.locked():
            data = self.read_record(name)
            if not data or data.get("token") != token:
                return None
            for key, value in changes.items():
                if value is None:
                    data.pop(key, None)
                else:
                    data[key] = value
            self.write_record(name, data)
            return data

    def remove_files(self, name: str) -> list[str]:
        removed = []
        for suffix in (".log", ".log.1", ".result", ".json"):
            path = self.path_of(name, suffix)
            if path.exists():
                path.unlink()
                removed.append(path.name)
        return removed

    def all_names(self) -> list[str]:
        directory = self.state_dir()
        return sorted(path.stem for path in directory.glob("*.json")) if directory.is_dir() else []

    def log_tail(self, name: str, count: int) -> list[str]:
        """The last count lines of the job's output (all with count 0), reaching into <name>.log.1 after a rotation."""
        older = self.path_of(name, ".log.1")
        lines = tail_lines(self.path_of(name, ".log"), count)
        if older.exists() and (count <= 0 or len(lines) < count):
            lines = tail_lines(older, count - len(lines) if count > 0 else 0) + lines
        return lines

    def job_bytes(self, name: str) -> int:
        total = 0
        for suffix in (".log", ".log.1", ".result", ".json"):
            with contextlib.suppress(OSError):
                total += self.path_of(name, suffix).stat().st_size
        return total


def state_of(data: Record, *, identity: bool = True) -> str:
    """The recorded state, or gone when the runner died without recording an end (runner_alive; identity=False:
    by its PID only)."""
    state = str(data.get("state") or "starting")
    if state in FINAL:
        return state
    runner = data.get("runner_pid")
    alive = runner_alive(data, identity=identity)  # a reused PID (another start time) is not this job's runner
    if data.get("stopped_at") and not alive:
        return "stopped"
    if runner and not alive:
        return "gone"
    return state


def seconds(value: float) -> str:
    if value < 60:
        return f"{value:.1f} s"
    minutes, rest = divmod(int(value), 60)
    if minutes < 60:
        return f"{minutes}m{rest:02d}s"
    hours, minutes = divmod(minutes, 60)
    return f"{hours}h{minutes:02d}m"


tail_lines = mux_shared.tail_lines


class Log:
    """The job's log, 0600: past half of LOG_MAX_BYTES the current part moves to <name>.log.1."""

    def __init__(self, path: Path, max_bytes: float) -> None:
        self.path = path
        self.part = max(4096, int(max_bytes // 2))
        self.handle = self.open()
        self.size = 0

    def open(self):  # noqa: ANN201
        fd = os.open(self.path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        return os.fdopen(fd, "wb", buffering=0)

    def write(self, data: bytes) -> None:
        if self.size + len(data) > self.part and self.size:
            self.handle.close()
            os.replace(self.path, self.path.with_name(self.path.name + ".1"))
            self.handle = self.open()
            self.size = 0
            marker = f"[{PROG}: earlier output is in {self.path.name}.1; older output was dropped]\n".encode()
            self.handle.write(marker)
            self.size += len(marker)
        with contextlib.suppress(OSError):
            self.handle.write(data)
            self.size += len(data)

    def close(self) -> None:
        with contextlib.suppress(OSError):
            self.handle.close()


# What the terminal shows, as plain lines for the log: escape sequences (CSI, OSC, DCS/SOS/PM/APC, two-byte) go,
# and so do other control characters but tab, newline and carriage return.
ESCAPE = re.compile(rb"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[PX^_][^\x1b]*\x1b\\|[ -/]*[0-~])")
ESCAPE_START = re.compile(rb"\x1b(?:\[[0-?]*[ -/]*|\][^\x07\x1b]*\x1b?|[PX^_][^\x1b]*\x1b?|[ -/]*)\Z")  # cut short
LOG_CONTROL = re.compile(rb"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]")
CRLF = re.compile(rb"\r+\n")
HELD_MAX = 4096  # an unfinished escape sequence longer than this is dropped
LINE_MAX = 65536  # an unfinished line longer than this goes to the log at once
PARTIAL_S = 1.0  # an unfinished line (a prompt, a progress bar) goes to the log after this long


class LogText:
    """The job's terminal output as the log's plain text: no escape sequences, LF line ends, and a carriage return
    starting its line over (a progress bar keeps its last state), as the terminal shows it. A line still unfinished
    after PARTIAL_S goes to the log as far as it is; a carriage return after that starts a new log line. A chunk may
    end anywhere (inside an escape sequence, between CR and LF): feed() holds that much back for the next one."""

    def __init__(self, partial_s: float = PARTIAL_S) -> None:
        self.partial_s = partial_s
        self.held = b""  # the end of the last chunk, not yet understood
        self.line = b""  # the current line, not yet in the log (a leading CR: it starts over)
        self.open = False  # part of the current line is in the log already
        self.since: float | None = None  # when self.line began waiting

    def feed(self, data: bytes, now: float | None = None) -> bytes:
        data = self.held + data
        self.held = b""
        cut = ESCAPE_START.search(data)
        if cut:
            data, rest = data[:cut.start()], data[cut.start():]
            self.held = rest if len(rest) <= HELD_MAX else b""
        body = data.rstrip(b"\r")
        self.held = data[len(body):] + self.held  # a CR at the end may be half a CRLF
        text = CRLF.sub(b"\n", LOG_CONTROL.sub(b"", ESCAPE.sub(b"", body)))
        *lines, last = text.split(b"\n")
        out = b""
        for line in lines:
            out += self.settle(self.line + line) + b"\n"
            self.line, self.since = b"", None
        self.extend(last, time.monotonic() if now is None else now)
        return out + self.tick(now, force=len(self.line) > LINE_MAX)

    def settle(self, line: bytes) -> bytes:
        """A finished line (or one waiting too long) as the log gets it, given what it has of it already."""
        restarted = b"\r" in line
        line = line.rsplit(b"\r", 1)[-1]
        out = (b"\n" if self.open and restarted else b"") + line
        self.open = False
        return out

    def extend(self, text: bytes, now: float) -> None:
        if not text:
            return
        line = self.line + text
        if b"\r" in line:
            line = b"\r" + line.rsplit(b"\r", 1)[1]
        self.line = line
        if self.since is None:
            self.since = now

    def tick(self, now: float | None = None, force: bool = False) -> bytes:
        """The unfinished line, once it waited PARTIAL_S (or at once with force)."""
        now = time.monotonic() if now is None else now
        if not self.line.strip(b"\r") or self.since is None:
            return b""
        if not force and now - self.since < self.partial_s:
            return b""
        out = self.settle(self.line)
        self.line, self.since, self.open = b"", None, True
        return out

    def close(self) -> bytes:
        """The rest at the end of the output: the unfinished line as it is, no unfinished escape sequence."""
        out = self.tick(force=True)
        self.held = self.line = b""
        return out


DEFAULT_SIZE = struct.pack("HHHH", 24, 80, 0, 0)
# On a terminal git, gh, systemctl and the like page their output: a job is unattended, its pager would wait for keys.
NO_PAGER = {"PAGER": "cat", "GIT_PAGER": "cat"}


def window_size(fd: int) -> bytes | None:
    """The terminal size of fd (TIOCGWINSZ), None when it is no terminal or knows no size."""
    try:
        size = fcntl.ioctl(fd, termios.TIOCGWINSZ, bytes(8))
    except OSError:
        return None
    rows, cols, _, _ = struct.unpack("HHHH", size)
    return size if rows and cols else None


def set_size(fd: int, size: bytes) -> None:
    with contextlib.suppress(OSError):
        fcntl.ioctl(fd, termios.TIOCSWINSZ, size)


# Owners -----------------------------------------------------------------------------------------

LANE_FILE = re.compile(r"[^A-Za-z0-9_.-]")  # mux_lane.state.state_path's sanitizing of a lane name


def lane_live(lane: str) -> bool:
    """Whether lane `lane` is open on this machine: its start record (<lane>.lane, a local lane) or its mirror
    (<lane>.mirror, a lane started from another machine) is in the lane state directory. By name: a lane
    restarted under its name has a new generation, and its jobs from before stay its own."""
    directory = mux_shared.lane_state_dir()
    stem = LANE_FILE.sub("_", lane)
    return any((directory / f"{stem}{suffix}").exists() for suffix in (".lane", ".mirror"))


def other_live_lane(data: Record) -> str | None:
    """The live lane that owns this record when it is not the caller's (a lane re-runs its own names, and the
    coordinator, outside any lane, the names it owns)."""
    lane = data.get("owner_lane")
    if not lane or lane == mux_shared.lane_var():  # the caller's own
        return None
    return str(lane) if lane_live(str(lane)) else None


# The runner, inside the job's window or tab -------------------------------------------------

@contextlib.contextmanager
def no_ttou():
    previous = signal.signal(signal.SIGTTOU, signal.SIG_IGN)
    try:
        yield
    finally:
        signal.signal(signal.SIGTTOU, previous)


def give_terminal(pgid: int) -> bool:
    """Make pgid the terminal's foreground group (Ctrl-C typed in the window reaches the job)."""
    if not os.isatty(0):
        return False
    with no_ttou(), contextlib.suppress(OSError):
        os.tcsetpgrp(0, pgid)
        return True
    return False


class Runner:
    def __init__(self, core: JobCore, name: str, token: str, command: list[str]) -> None:
        self.core, self.provider, self.store = core, core.provider, core.store
        self.name, self.token, self.command = name, token, command
        self.ids: Record = {}  # the record's IDs and this runner's own (provider.own_ids)
        self.child: subprocess.Popen[bytes] | None = None
        self.hung_up = False
        self.summary = summarize(command)

    def say(self, text: str) -> None:
        sys.stdout.write(f"{PROG} {self.name}: {text}\n")
        sys.stdout.flush()

    def report(self, state: str, msg: str = "") -> None:
        """The job's state beside its pane (sidebar_status): Rex's program status message, or the title that
        stands for the pane where the status takes its label's place (job-<name>: ..., no log hint)."""
        title = f"{label_of(self.name)}{msg.split('. Log:')[0][len(self.name):]}" if msg else ""
        with contextlib.suppress(JobError, OSError):
            self.provider.sidebar_status(self.ids, label_of(self.name), SOURCE, state, msg, title=title)

    def alert(self, state: str, msg: str, asked: bool) -> None:
        """The end, as a notification: with --notify, or always where the sidebar shows no program's status (the
        program-status capability: only Rex's notifies an end by itself)."""
        if not asked and mux_provider.has(self.provider, Capability.PROGRAM_STATUS):
            return
        title = f"Job {self.name} {'done' if state == 'done' else 'failed'}"
        with contextlib.suppress(JobError, OSError):
            self.provider.notify(title, msg, sound="done" if state == "done" else "request", here=True)

    def close_own(self, data: Record) -> None:
        """Close its own window or tab, verified as any close is (a moved pane has a new ID)."""
        with contextlib.suppress(JobError, OSError):
            found = self.provider.locate({**data, **self.provider.own_ids()}, label_of(self.name))
            if found:
                self.provider.close_pane(str(found[self.provider.id_keys[0]]))

    def signal_job(self, signum: int) -> None:
        child = self.child
        if child and child.returncode is None:
            with contextlib.suppress(OSError):
                os.killpg(child.pid, signum)

    def on_hangup(self, signum: int, _frame: Any) -> None:
        self.hung_up = True
        self.signal_job(signum)

    def run(self) -> int:
        signal.signal(signal.SIGHUP, self.on_hangup)
        signal.signal(signal.SIGTERM, lambda signum, _: self.signal_job(signum))
        # Ctrl-C is the job's: it decides how to end. A handler, not SIG_IGN, which the job would inherit.
        signal.signal(signal.SIGINT, lambda *_: None)
        ids = self.provider.own_ids()
        began = time.time()
        with self.store.locked():
            data = self.store.read_record(self.name)
            if data and data.get("token") == self.token and not data.get("stopping_at"):
                data.update(runner_pid=os.getpid(), runner_started=pid_started(os.getpid()), started_at=began,
                            state="running", **ids)
                self.store.write_record(self.name, data)
        if not data or data.get("token") != self.token:
            self.say("no record of this run (a newer run replaced it, or it was cleaned); not running it")
            return 1
        self.ids = {**data, **ids}
        if not self.command:  # the launch passes only the runner: the command comes from the record
            self.command = [str(word) for word in data.get("command") or []]
            self.summary = summarize(self.command)
        if data.get("stopping_at"):
            # `stop` came first (the job was still starting): it records the stop; run nothing, close the window.
            self.say(f"stopped by {PROG} stop before it started; not running it")
            self.report("clear")
            self.close_own({**data, **ids})
            return 143
        if not self.command:
            self.say("its record holds no command; not running it")
            return 2
        log = Log(self.store.path_of(self.name, ".log"), knob("LOG_MAX_BYTES"))
        self.lane_markers(data)
        self.report("working", f"{self.name}: {self.summary} running since {hhmmss(began)}")
        self.say(f"running {self.summary} since {hhmmss(began)}; log {self.store.path_of(self.name, '.log')}")
        try:
            code = self.execute(log)
        finally:
            log.close()
        return self.finish(code, began)

    def lane_markers(self, data: Record) -> None:
        """A job started from a lane (its record's owner_lane) runs, like a service started from one, with the
        lane's markers (service_lane_env: LOOMATIC_LANE, LOOMATIC_LANE_SERVICE), whatever the fresh window or tab gave
        it, so the lane's rules hold for a script it runs; the --keep-open shell after it keeps them."""
        lane = data.get("owner_lane")
        if lane:
            os.environ.update(mux_shared.service_lane_env({"name": str(lane)}))

    def execute(self, log: Log) -> int:
        """Run the job with its output on a pseudo-terminal (so it colors and line-buffers as in a terminal); copy
        that output to the window unchanged and to the log as plain lines (LogText). Its process group is its own, the
        terminal's foreground (a Ctrl-C typed in the window reaches it); its stdin is /dev/null, not the window's
        terminal: a job runs unattended in a window nobody watches, so a command that asks "am I interactive?"
        (bootstrap's sudo deferral, a prompt) must get no and an end of input, never wait for typing there."""
        if self.hung_up:
            return 129
        try:
            reader, writer = os.openpty()
            pty = True
        except OSError:  # no pseudo-terminal left: a pipe, as before
            reader, writer = os.pipe()
            pty = False
        outer = next((fd for fd in (1, 0, 2) if os.isatty(fd)), None)  # the window's terminal, for its size
        size = window_size(outer) if outer is not None else None
        if pty:
            set_size(writer, size or DEFAULT_SIZE)
        try:
            self.child = subprocess.Popen(self.command, stdin=subprocess.DEVNULL, stdout=writer, stderr=writer,
                                          process_group=0, env={**os.environ, **NO_PAGER})
        except OSError as error:
            os.close(reader)
            os.close(writer)
            text = f"{PROG}: cannot run {self.summary}: {error}\n".encode()
            log.write(text)
            sys.stdout.buffer.write(text)
            sys.stdout.flush()
            return 127
        child = self.child
        recorded = self.store.update(self.name, self.token, job_pgid=child.pid)
        if self.hung_up:  # the window closed while the job was starting
            self.signal_job(signal.SIGHUP)
        elif recorded and recorded.get("stopping_at"):  # `stop` read the record before it named the group
            self.signal_job(signal.SIGTERM)
        owned = give_terminal(child.pid)
        if owned:  # a read of the terminal before it was the job's stopped it (SIGTTIN): go on
            with contextlib.suppress(OSError):
                os.killpg(child.pid, signal.SIGCONT)
        plain = LogText()

        def take(chunk: bytes) -> None:
            if text := plain.feed(chunk):
                log.write(text)
            with contextlib.suppress(OSError):
                sys.stdout.buffer.write(chunk)
                sys.stdout.flush()

        def read() -> bytes:
            try:
                return os.read(reader, 65536)
            except OSError:  # EIO: the last writer closed the terminal (Linux)
                return b""

        # The runner keeps its own writer open until the job has exited and its output is read: macOS drops a
        # terminal's unread output when its last writer closes, so a job that writes and exits at once lost it.
        mine: int | None = writer
        exited_at: float | None = None
        held = False
        try:
            while True:
                ready, _, _ = select.select([reader], [], [], 0.2)
                if ready:
                    chunk = read()
                    if not chunk:
                        break
                    take(chunk)
                elif text := plain.tick():
                    log.write(text)
                if pty and outer is not None and (now := window_size(outer)) and now != size:
                    size = now  # the window was resized: the job's terminal follows (it gets SIGWINCH from the window)
                    set_size(reader, size)
                if child.poll() is None:
                    continue
                # A process the job left behind may hold its terminal open (and keep writing): drain a moment, then
                # stop reading, whether or not output still comes. The same second bounds the first drain below: a
                # leftover that writes faster than this reads (`yes &`) would keep it readable forever.
                exited_at = exited_at or time.monotonic()
                if mine is not None:
                    while (time.monotonic() - exited_at <= 1.0 and select.select([reader], [], [], 0)[0]
                           and (chunk := read())):
                        take(chunk)
                    os.close(mine)
                    mine = None
                if time.monotonic() - exited_at > 1.0:
                    held = True
                    break
            code = child.wait()
            if held and pty:
                # Its terminal goes away: what the job left on it hangs up, as in a closed terminal (a pipe's reader
                # gone, before, ended it with SIGPIPE on its next write).
                with contextlib.suppress(OSError):
                    os.killpg(child.pid, signal.SIGHUP)
            if text := plain.close():
                log.write(text)
        finally:
            if mine is not None:
                os.close(mine)
            os.close(reader)
        if owned:
            give_terminal(os.getpgrp())
        return 128 - code if code < 0 else code

    def finish(self, code: int, began: float) -> int:
        ended = time.time()
        with self.store.locked():
            data = self.store.read_record(self.name)
            mine = bool(data and data.get("token") == self.token)
        stopped = bool(mine and data and data.get("stopping_at"))
        state = "stopped" if stopped else "gone" if self.hung_up else "done" if code == 0 else "failed"
        lines = self.store.log_tail(self.name, RESULT_LINES)
        why = {"stopped": f"stopped by {PROG} stop", "gone": f"its {self.provider.place} was closed (hangup)"}.get(state)
        text = [f"{PROG} {self.name}: exit {code} after {seconds(ended - began)} ({self.summary})" + (f"; {why}" if why else ""),
                f"started {clock(began)}, ended {clock(ended)}; cwd {data.get('cwd') if data else os.getcwd()}",
                f"log: {self.store.path_of(self.name, '.log')} ({PROG} log {self.name})"]
        if lines:
            text.append(f"last {len(lines)} lines of output:")
            text += [f"  {CONTROL.sub(' ', line).rstrip()}" for line in lines]
        else:
            text.append("no output")
        # Only a job that ran to its end with exit 0 is done: a stop or a hangup it caught and exited 0 on is not.
        text.append("RESULT: done" if state == "done" else f"RESULT: BLOCKED exit {code}" if code
                    else f"RESULT: BLOCKED {state} (exit 0)")
        if stopped:
            # Cleared before the end is recorded: `stop` closes the tab or window as soon as it reads the end, and a
            # clear sent after that close finds no pane.
            self.report("clear")
        if mine:
            self.store.write_private(self.store.path_of(self.name, ".result"), "\n".join(text) + "\n")
            changes: dict[str, Any] = dict(state=state, exit_code=code, ended_at=ended,
                                           duration_s=round(ended - began, 3), runner_pid=None)
            if state == "stopped":
                changes["stopped_at"] = ended
            self.store.update(self.name, self.token, **changes)
        notify_user = bool(mine and data and data.get("notify"))
        when = hhmmss(ended)
        if state == "done":
            msg = f"{self.name}: {self.summary} finished at {when} (exit 0, {seconds(ended - began)})"
            self.report("done", msg)
            self.alert("done", msg, notify_user)
        elif not stopped:
            msg = (f"{self.name}: {self.summary} failed at {when} (exit {code}, {seconds(ended - began)}). "
                   f"Log: {PROG} log {self.name}")
            self.report("error", msg)
            self.alert("error", msg, notify_user)
        if self.hung_up or stopped or not mine:
            return code
        assert data is not None
        if not data.get("keep_open"):
            # A failed job closes too, after its error report: the log and result stay on disk.
            stays = "the log and result stay" if code == 0 else f"the log and result stay: {PROG} log {self.name}"
            self.say(f"exit {code} after {seconds(ended - began)}; closing this {self.provider.place} ({stays})")
            # The multiplexer records the done or error report before it goes.
            time.sleep(knob("CLOSE_DELAY_S"))
            self.close_own(data)
            return code
        self.say(f"exit {code} after {seconds(ended - began)}; this {self.provider.place} stays open (--keep-open; "
                 f"close it: {PROG} clean {self.name})")
        self.store.update(self.name, self.token, shell_pid=os.getpid())
        shell = os.environ.get("SHELL") or "/bin/zsh"
        sys.stdout.flush()
        try:
            os.execv(shell, [f"-{Path(shell).name}"])  # a login shell, as the multiplexer opens its own terminals
        except OSError as error:
            self.say(f"cannot start your shell {shell}: {error}")
        return code


# Helpers of wait, stop and prune ----------------------------------------------------------

# The asynchronous-list check and the detach: mux_shared's, one copy with the lane engine's (a wait about to detach
# keeps what its notices need first: provider.prepare_notify).
async_list = mux_shared.async_list
detach = mux_shared.detach


def group_alive(pgid: int) -> bool:
    """Whether any process of the group is left (a zombie still counts until it is reaped)."""
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def ago(at: float, now: float) -> str:
    value = max(0.0, now - at)
    return f"{value / 86400:.1f} d" if value >= 86400 else seconds(value)


# The operations, over one provider ----------------------------------------------------------

class JobCore:
    """mux-job over `provider`: an entry module runs JobCore(<its provider>, its doc, itself).main(argv)."""

    def __init__(self, provider: Provider, doc: str = "", runner_file: Path | None = None) -> None:
        self.provider = provider
        self.doc = doc or __doc__ or ""
        self.runner_file = runner_file or Path(__file__).resolve()
        self.store = Store(provider.name)

    knob = staticmethod(knob)

    # the job's window or tab ----------------------------------------------------------------

    def handle(self, data: Record) -> str | None:
        """The ID of the job's terminal (Rex block, Herdr pane) that open checks and closes use."""
        value = data.get(self.provider.id_keys[0])
        return str(value) if value else None

    def locate(self, data: Record) -> Record | None:
        """The job's window or tab where it is now (provider.locate: a moved one is followed, and its new IDs
        recorded); None when it is gone; JobError when the provider cannot tell."""
        if not self.handle(data):
            return None
        found = self.provider.locate(data, label_of(data.get("name")))
        if found is not None:
            moved = {key: found.get(key) for key in self.provider.id_keys if found.get(key) != data.get(key)}
            if moved:
                if data.get("token"):
                    with contextlib.suppress(OSError):
                        self.store.update(str(data.get("name")), str(data.get("token")), **moved)
                data.update(moved)
        return found

    def close(self, data: Record) -> None:
        """Close the job's window or tab when open; never fails the caller."""
        with contextlib.suppress(JobError):
            found = self.locate(data)
            if found:
                self.provider.close_pane(str(found[self.provider.id_keys[0]]))

    def where(self, data: Record) -> str:
        return self.provider.where(label_of(data.get("name")), data)

    def stray(self, workspace: str, name: str) -> str | None:
        """A refusal when something labeled job-<name> is open that no record owns, in any workspace (the records
        are this machine's, whatever workspace a job opened in)."""
        label = label_of(name)
        rows = [row for row in self.provider.list_panes(None) if row.label == label]
        if not rows:
            return None
        subject, reading = self.provider.read_hint(rows[0], workspace)
        return (f"{subject} is labeled {label} but {PROG} has no record of it (left over or started by hand); "
                f"read it ({reading}) and close it yourself, then run again")

    # run ----------------------------------------------------------------------------------

    def is_open(self, data: Record) -> bool:
        return self.locate(data) is not None

    def window_gone(self, data: Record) -> bool:
        """A job that never got a runner and whose window or tab closed (it failed to start, or was closed)."""
        if data.get("runner_pid") or not self.handle(data):
            return False
        try:
            return not self.is_open(data)
        except JobError:
            return False

    def owner_fields(self) -> Record:
        """Who starts a job, from the environment only: the lane (LOOMATIC_LANE) and its generation, and the
        caller's terminal (REX_BLOCK, HERDR_PANE_ID). Absent ones are not recorded (old records have none of them).
        A lane started before the rename (only its former variables set) records the unnamed lane, which owns
        nothing."""
        lane = mux_shared.lane_var() or (mux_shared.UNNAMED_LANE if mux_shared.in_lane_env() else "")
        fields = {"owner_lane": lane, "owner_generation": mux_shared.lane_var("_GENERATION") if lane else None,
                  "owner_pane": os.environ.get(self.provider.pane_env) if self.provider.pane_env else None}
        return {key: value for key, value in fields.items() if value}

    def owner_of(self, data: Record, panes: dict[str, bool | None] | None = None) -> tuple[str, str | None]:
        """The owner to show (the lane, else the pane, else -) and its tag: closed (its lane is no longer open here),
        pane gone (its terminal no longer exists), live, or None (no owner recorded, or it cannot tell)."""
        lane, pane = data.get("owner_lane"), data.get("owner_pane")
        label = str(lane or pane or "-")
        if not lane and not pane:
            return label, None
        if lane and not lane_live(str(lane)):
            return label, "closed"
        if pane:
            panes = {} if panes is None else panes
            if pane not in panes:
                try:
                    panes[pane] = self.provider.pane_alive(str(pane))
                except JobError:
                    panes[pane] = None
            if panes[pane] is None:
                return label, None
            if not panes[pane]:
                return label, "pane gone"
        return label, "live"

    def free_name(self, name: str) -> str:
        """A name like `name` with no record, for a refusal to suggest."""
        for number in range(2, 100):
            suffix = f"-{number}"
            candidate = name[:28 - len(suffix)].rstrip("-") + suffix
            if NAME.fullmatch(candidate) and self.store.read_record(candidate) is None:
                return candidate
        return f"{name[:20].rstrip('-')}-{secrets.token_hex(3)}"

    def runner_argv(self, name: str, token: str, command: list[str] | None = None) -> list[str]:
        """The runner's command line; without `command` (the launch's) it runs the one its record holds."""
        return [sys.executable, "-B", str(self.runner_file), "runner", name, "--token", token,
                *(["--", *command] if command else [])]

    def run(self, args: argparse.Namespace) -> int:
        name = args.name
        cwd = Path(args.cwd).expanduser().resolve() if args.cwd else Path.cwd()
        if not cwd.is_dir():
            raise JobError(f"--cwd {cwd} is not a directory")
        workspace = (self.provider.resolve_workspace(args.workspace) if args.workspace
                     else self.provider.own_workspace())
        token = secrets.token_hex(4)
        summary = summarize(args.command)
        replaced = ""
        self.auto_prune()
        with self.store.locked():
            old = self.store.read_record(name)
            if old:
                state = state_of(old)
                if state not in FINAL and not self.window_gone(old):
                    raise JobError(f"{name} is still {state} ({self.where(old)}); wait for it "
                                   f"({PROG} wait {name}) or stop it ({PROG} stop {name})")
                owner = other_live_lane(old)
                if owner:
                    raise JobError(f"{name} is a finished job ({state if state in FINAL else 'gone'}) of lane "
                                   f"{owner}, which is still open: its log and result are that lane's evidence, so "
                                   f"this run does not replace them. Use a different name, for example "
                                   f"{self.free_name(name)}")
                if self.is_open(old):
                    self.close(old)
                    replaced = f" (closed the {self.provider.place} of its previous run, {state})"
                self.store.remove_files(name)
            refusal = self.stray(workspace, name)
            if refusal:
                raise JobError(refusal)
            data: Record = {"backend": self.provider.name, "name": name, "token": token, "cwd": str(cwd),
                            "command": args.command, "summary": summary, "keep_open": bool(args.keep_open),
                            "notify": bool(args.notify), "created_at": time.time(), "state": "starting",
                            "log": str(self.store.path_of(name, ".log")),
                            "result": str(self.store.path_of(name, ".result")), **self.owner_fields()}
            self.store.write_record(name, data)
            # The log exists (empty, 0600) from now on.
            Log(self.store.path_of(name, ".log"), knob("LOG_MAX_BYTES")).close()
        try:
            # Only the runner: it reads the command from the record (no length limit on a line Herdr types, and
            # no arguments in a process listing or the shell's history).
            ids = self.provider.open_pane(workspace, label_of(name), cwd, self.runner_argv(name, token),
                                          {**self.provider.child_env(), **runner_env()})
        except JobError:
            with self.store.locked():
                current = self.store.read_record(name)
                if current and current.get("token") == token:
                    self.store.remove_files(name)
            raise
        data = self.store.update(name, token, **ids) or {**data, **ids}
        print(f"started job {name}: {summary} in {self.where(data)}{replaced}\n"
              f"log: {self.store.path_of(name, '.log')}\nresult: {self.store.path_of(name, '.result')}\n"
              f"wait: {PROG} wait {name} (--foreground in a shell; Pi: job_wait); status: {PROG} status {name}; "
              f"stop: {PROG} stop {name}")
        return 0

    # wait ---------------------------------------------------------------------------------

    def finished_now(self, names: list[str]) -> dict[str, Record]:
        found = {}
        for name in names:
            data = self.store.read_record(name)
            if data is None:
                found[name] = {"state": "gone", "missing": True}
                continue
            # By the runner's PID only: a wait spawns no process (no `ps` for its start time), so a runner PID
            # reused by another process keeps it waiting until its timeout, as before; status, stop, run and prune
            # check the start time.
            state = state_of(data, identity=False)
            if state in FINAL or self.window_gone(data):
                found[name] = {**data, "state": state if state in FINAL else "gone"}
        return found

    def outcome_text(self, name: str, data: Record) -> str:
        if data.get("missing"):
            return f"{PROG} {name}: its record is gone (cleaned, or replaced by a new run)."
        result = self.store.path_of(name, ".result")
        if data["state"] != "gone" or result.exists():
            with contextlib.suppress(OSError):
                return result.read_text().rstrip("\n")
        return (f"{PROG} {name}: its {self.provider.place} closed or its runner died before it finished, so it left "
                f"no result (state gone). Log: {self.store.path_of(name, '.log')} ({PROG} log {name}); run it again "
                f"if needed.\n"
                f"RESULT: BLOCKED gone")

    def wait_for(self, names: list[str], minutes: float) -> str:
        deadline = time.monotonic() + minutes * 60
        poll = knob("POLL_S")
        events: EventStream | None = None
        with contextlib.suppress(OSError, JobError):
            # The jobs' own records wake it (the same on both providers: no multiplexer connection); a window or
            # tab closed before its runner wrote is the EVENT_BACKSTOP_S check.
            events = StateFileWatcher(self.store.private_dir(), names)
        try:
            while True:
                found = self.finished_now(names)
                if found:
                    if len(found) < len(names):
                        time.sleep(min(COALESCE_S, max(0.0, deadline - time.monotonic())))
                        found = self.finished_now(names)
                    parts = [self.outcome_text(name, found[name]) for name in names if name in found]
                    rest = [name for name in names if name not in found]
                    if rest:
                        parts.append(f"Still running: {', '.join(rest)}; wait on them: {PROG} wait {' '.join(rest)}")
                    return "\n\n".join(parts)
                left = deadline - time.monotonic()
                if left <= 0:
                    return (f"{PROG} wait: {', '.join(names)} still running after {minutes:g} min. Inspect "
                            f"({PROG} status; {PROG} log <name>), then wait again ({PROG} wait {' '.join(names)}) or "
                            f"stop ({PROG} stop <name>); never drop it.")
                if events is not None:
                    keys = ({str(self.handle(data)) for name in names
                             if (data := self.store.read_record(name)) and self.handle(data)}
                            if events.needs_keys else set())
                    got = events.next(keys, min(left, EVENT_BACKSTOP_S if (keys or not events.needs_keys) else poll))
                    if got is None:
                        events.close()
                        events = None
                else:
                    time.sleep(min(left, poll))
        finally:
            if events is not None:
                events.close()

    def wake_codex(self, thread: str, message: str) -> None:
        """codex queue the outcome; when that fails, tell the user (the provider's notify) and log it."""
        note = ""
        try:
            done = subprocess.run(["codex", "queue", "--thread", thread, "--message", message], capture_output=True,
                                  text=True, timeout=120, check=False)
            if done.returncode == 0:
                return
            note = (done.stderr or done.stdout).strip()[:300] or f"exit {done.returncode}"
        except (OSError, subprocess.TimeoutExpired) as error:
            note = str(error)
        title = f"{PROG} wait could not wake Codex thread {thread}"
        with contextlib.suppress(JobError, OSError):
            self.provider.notify(title, message, sound="request")
        log = self.store.private_dir() / "wait.log"
        with contextlib.suppress(OSError), os.fdopen(os.open(log, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600),
                                                     "a") as handle:
            handle.write(f"{clock(time.time())} codex queue --thread {thread} failed ({note}); message:\n{message}\n")

    def wait(self, args: argparse.Namespace, parser: argparse.ArgumentParser) -> int:
        if args.timeout_min <= 0:
            parser.error("--timeout-min must be positive")
        if not args.foreground and not args.thread:
            args.thread = os.environ.get("CODEX_THREAD_ID")
            # Claude Code wakes on a background command's exit: the foreground wait is its only mode.
            args.foreground = not args.thread and bool(os.environ.get("CLAUDE_CODE_SESSION_ID"))
        if not args.foreground and not args.thread:
            parser.error("no Codex thread: run it from a Codex shell command or pass --thread; Claude Code "
                         "(CLAUDE_CODE_SESSION_ID), Pi (the job_wait tool), Antigravity and a shell wait with "
                         "--foreground")
        names = list(dict.fromkeys(args.names))
        unknown = [name for name in names if self.store.read_record(name) is None]
        if unknown:
            raise JobError(f"no job named {', '.join(unknown)} ({PROG} status lists them)")
        if args.foreground and async_list():
            print(f"{PROG} wait {' '.join(names)}: {ASYNC_REFUSAL}", file=sys.stderr)
            return 1

        def stopped(signum: int, _frame: object) -> None:
            for events in list(EventStream.OPEN):  # an event child is in this wait's group, not the signaller's
                with contextlib.suppress(OSError):
                    events.close(grace=1)
            with contextlib.suppress(OSError, ValueError):
                print(f"{PROG} wait {' '.join(names)}: stopped by {signal.Signals(signum).name}; the jobs were not "
                      f"touched ({PROG} status).", flush=True)
            os._exit(0)

        if args.foreground:
            with contextlib.suppress(OSError):
                os.setpgid(0, 0)  # a stop of this wait never reaches the caller's shell
            for signum in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
                signal.signal(signum, stopped)
            print(self.wait_for(names, args.timeout_min), flush=True)
            return 0
        self.provider.prepare_notify()
        if not detach():
            print(f"armed: {PROG} wait {' '.join(names)} wakes Codex thread {args.thread} within {args.timeout_min:g} "
                  f"min (codex queue: a Codex on the shared app-server only; in embedded Codex use --foreground)")
            return 0
        signal.signal(signal.SIGTERM, stopped)
        self.wake_codex(str(args.thread), self.wait_for(names, args.timeout_min))
        return 0

    # status, log, stop, clean -------------------------------------------------------------

    def describe(self, name: str, data: Record, panes: dict[str, bool | None] | None = None) -> Record:
        state = state_of(data)
        if state not in FINAL and self.window_gone(data):
            state = "gone"
        try:
            window = self.is_open(data)
        except JobError:
            window = None
        now = time.time()
        started = data.get("started_at") or data.get("created_at") or now
        row: Record = {"name": name, "state": state, "summary": data.get("summary"), "exit_code": data.get("exit_code"),
                       "started_at": started, "ended_at": data.get("ended_at"),
                       "duration_s": data.get("duration_s") if state in FINAL else round(now - started, 3),
                       "window_open": window, **{key: data.get(key) for key in self.provider.id_keys},
                       "cwd": data.get("cwd"),
                       "keep_open": data.get("keep_open"),
                       "log": str(self.store.path_of(name, ".log")), "result": str(self.store.path_of(name, ".result"))
                       if self.store.path_of(name, ".result").exists() else None}
        owner, tag = self.owner_of(data, panes)
        row.update(owner=owner, owner_state=tag, owner_lane=data.get("owner_lane"),
                   owner_generation=data.get("owner_generation"), owner_pane=data.get("owner_pane"))
        return row

    def status(self, names: list[str], as_json: bool) -> int:
        chosen = names or self.store.all_names()
        rows = []
        panes: dict[str, bool | None] = {}  # one check per owner pane
        for name in chosen:
            data = self.store.read_record(name)
            if data is None:
                raise JobError(f"no job named {name} ({PROG} status lists them)")
            rows.append(self.describe(name, data, panes))
        if as_json:
            print(json.dumps({"jobs": rows}, indent=2))
            return 0
        for row in rows:
            detail = f"exit {row['exit_code']}, " if row["exit_code"] is not None else ""
            detail += seconds(float(row["duration_s"] or 0))
            place = self.provider.place
            window = {True: f"{place} open", False: f"{place} closed", None: f"{place} unknown"}[row["window_open"]]
            hint = f"wait: {PROG} wait {row['name']}" if row["state"] not in FINAL else f"log: {PROG} log {row['name']}"
            owner = f"owner {row['owner']}" + (f" ({row['owner_state']})"
                                               if row["owner_state"] in ("closed", "pane gone") else "")
            print(f"{row['name']}\t{row['state']} ({detail})\t{row['summary']}\t{window}\t{owner}\t{hint}")
        return 0

    def show_log(self, name: str, lines: int) -> int:
        if self.store.read_record(name) is None:
            raise JobError(f"no job named {name} ({PROG} status lists them)")
        for line in self.store.log_tail(name, lines):
            print(line)
        return 0

    def end_group(self, name: str, pgid: int) -> None:
        """SIGTERM the job's process group, then SIGKILL: done once the runner recorded the end and no process of the
        group is left; a member that outlives SIGTERM (it ignores it, or the direct child died first) gets SIGKILL."""
        for signum in (signal.SIGTERM, signal.SIGKILL):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pgid, signum)
            deadline = time.monotonic() + knob("STOP_S" if signum == signal.SIGTERM else "KILL_S")
            while time.monotonic() < deadline:
                if state_of(self.store.read_record(name) or {}) in FINAL and not group_alive(pgid):
                    return
                time.sleep(0.1)

    def stop(self, names: list[str]) -> int:
        failed = 0
        for name in names:
            with self.store.locked():
                data = self.store.read_record(name)
                if data is not None and state_of(data) not in FINAL:
                    data["stopping_at"] = time.time()
                    self.store.write_record(name, data)
            if data is None:
                print(f"{name}: no such job")
                failed = 1
                continue
            state = state_of(data)
            if state in FINAL:
                print(f"{name}: already {state}; nothing to stop ({PROG} clean {name} closes its {self.provider.place})")
                continue
            pgid = data.get("job_pgid")
            if pgid:
                self.end_group(name, int(pgid))
            target = {**data, **(self.store.read_record(name) or {})}
            if self.handle(target):
                self.close(target)
            # A runner hung up by the close records the end itself: give it a moment, then read the record again.
            deadline = time.monotonic() + knob("STOP_RECORD_S")
            while time.monotonic() < deadline:
                current = self.store.read_record(name) or {}
                if state_of(current) in FINAL or not current.get("runner_pid"):
                    break
                time.sleep(0.1)
            now = self.store.read_record(name) or {}
            late = now.get("job_pgid")
            if not pgid and late and now.get("token") == data.get("token") and group_alive(int(late)):
                # The runner named the group after this stop read the record (it then sent SIGTERM itself): a group
                # that outlives that and the close still gets the escalation.
                self.end_group(name, int(late))
            with self.store.locked():
                latest = self.store.read_record(name)
                if latest and latest.get("token") == data.get("token") and state_of(latest) not in FINAL:
                    # No runner left to record it (it never started, or died): record the stop here.
                    ended = time.time()
                    started = latest.get("started_at") or latest.get("created_at") or ended
                    latest.update(state="stopped", exit_code=143, ended_at=ended, stopped_at=ended,
                                  duration_s=round(ended - started, 3), runner_pid=None)
                    self.store.write_record(name, latest)
                    self.store.write_private(self.store.path_of(name, ".result"),
                                             f"{PROG} {name}: stopped by {PROG} stop before it recorded an end "
                                             f"({latest.get('summary')})\nRESULT: BLOCKED exit 143\n")
            latest = self.store.read_record(name) or {}
            still = bool(self.handle(target)) and self.is_open(target)
            code = latest.get("exit_code")
            print(f"{name}: stopped (exit {143 if code is None else code}); {self.provider.place} "
                  f"{'still open: ' + str(self.handle(target)) if still else 'closed'}; "
                  f"log {self.store.path_of(name, '.log')}")
            failed |= int(still)
        return failed

    def clean(self, names: list[str], keep_files: bool) -> int:
        self.auto_prune()
        chosen = names or self.store.all_names()
        lane = mux_shared.lane_var() or (mux_shared.UNNAMED_LANE if mux_shared.in_lane_env() else "")
        others = []
        if not names and lane:
            # Inside a lane a bare clean touches only that lane's jobs: another lane's failure is its evidence.
            mine = [name for name in chosen if (self.store.read_record(name) or {}).get("owner_lane") == lane]
            others = [name for name in chosen if name not in mine]
            chosen = mine
        failed = 0
        for name in chosen:
            data = self.store.read_record(name)
            if data is None:
                print(f"{name}: no such job")
                failed = 1
                continue
            state = state_of(data)
            if state not in FINAL and not self.window_gone(data):
                if names:
                    print(f"{name}: still {state}; stop it first ({PROG} stop {name})")
                    failed = 1
                continue
            was_open = self.is_open(data)
            if was_open:
                self.close(data)
            if self.is_open(data):
                print(f"{name}: {self.where(data)} is still open")
                failed = 1
                continue
            removed = []
            if not keep_files:
                with self.store.locked():
                    current = self.store.read_record(name)
                    if current and current.get("token") == data.get("token"):
                        removed = self.store.remove_files(name)
            print(f"{name}: {state}; " + (f"{self.provider.place} closed" if was_open else f"no {self.provider.place}") +
                  (f"; removed {', '.join(removed)}" if removed else "; files kept"))
        if others:
            print(f"left {len(others)} job{'s' if len(others) != 1 else ''} of other owners alone (inside lane "
                  f"{lane} a bare clean touches only its own; {PROG} status lists them)")
        return failed

    # prune --------------------------------------------------------------------------------

    def prune(self, dry_run: bool, auto: bool = False) -> int:
        """Remove expired jobs: done after PRUNE_DONE_H, failed/stopped/gone after PRUNE_FAILED_D, then the oldest
        finished (done first) while the records exceed PRUNE_MAX_JOBS or their files PRUNE_MAX_BYTES. Never a running
        job, never an open --keep-open window, never one whose window it cannot check."""
        now = time.time()
        limits = {"done": knob("PRUNE_DONE_H") * 3600}
        other_limit = knob("PRUNE_FAILED_D") * 86400
        max_jobs, max_bytes = knob("PRUNE_MAX_JOBS"), knob("PRUNE_MAX_BYTES")
        rows: list[tuple[str, Record, str, float, int]] = []  # name, record, state, ended, bytes
        count = size = 0
        for name in self.store.all_names():
            data = self.store.read_record(name)
            if data is None:
                continue
            files = self.store.job_bytes(name)
            count, size = count + 1, size + files
            state = state_of(data)
            if state not in FINAL:
                if not self.window_gone(data):
                    continue  # running (or starting): never
                state = "gone"
            ended = data.get("ended_at") or data.get("created_at")
            if not isinstance(ended, (int, float)):
                with contextlib.suppress(OSError):
                    ended = self.store.path_of(name, ".json").stat().st_mtime
            rows.append((name, data, state, float(ended or now), files))
        expired = [row for row in rows if now - row[3] > limits.get(row[2], other_limit)]
        gone = {row[0] for row in expired}
        rest = sorted((row for row in rows if row[0] not in gone), key=lambda row: (row[2] != "done", row[3]))
        chosen: list[tuple[tuple[str, Record, str, float, int], str, bool]] = []
        for row, why in [*((row, "expired") for row in expired), *((row, "over the cap") for row in rest)]:
            if why != "expired" and count <= max_jobs and size <= max_bytes:
                break
            try:
                was_open = self.is_open(row[1])
            except JobError:
                continue  # cannot tell whether its window is open: never
            if was_open and row[1].get("keep_open"):
                continue  # an open --keep-open window: never
            chosen.append((row, why, was_open))
            count, size = count - 1, size - row[4]
        pruned = []
        for (name, data, state, ended, _), why, was_open in chosen:
            what = f"{name}: {state}, ended {ago(ended, now)} ago ({why})"
            if dry_run:
                print(f"{what}; would remove" + (f" and close its {self.provider.place}" if was_open else ""))
                continue
            if was_open:
                self.close(data)
                if self.is_open(data):
                    if not auto:
                        print(f"{what}; {self.where(data)} is still open: kept")
                    continue
            with self.store.locked():
                current = self.store.read_record(name)
                removed = self.store.remove_files(name) if current and current.get("token") == data.get("token") else []
            if removed:
                pruned.append(name)
                if not auto:
                    print(f"{what}; removed {', '.join(removed)}")
        if auto:
            if pruned:
                print(f"{PROG}: pruned {len(pruned)} expired job{'s' if len(pruned) != 1 else ''} "
                      f"({', '.join(pruned)}; {PROG} prune --dry-run shows what is next)", file=sys.stderr)
        elif not chosen:
            print(f"nothing to prune (done jobs go after {knob('PRUNE_DONE_H'):g} h, failed, stopped or "
                  f"gone ones after {knob('PRUNE_FAILED_D'):g} days, the oldest finished past "
                  f"{max_jobs:g} jobs or {max_bytes / 1024 ** 2:g} MiB)")
        return 0

    def auto_prune(self) -> None:
        """The automatic prune of run and clean: at most every PRUNE_EVERY_S, off with MUX_JOB_AUTO_PRUNE=0; it never
        fails its caller."""
        if switch("AUTO_PRUNE") == "0":
            return
        with contextlib.suppress(JobError, OSError):
            stamp = self.store.private_dir() / ".pruned"
            with self.store.locked():
                with contextlib.suppress(FileNotFoundError):
                    last = stamp.stat().st_mtime
                    if 0 <= time.time() - last < PRUNE_EVERY_S:
                        return
                stamp.touch()
            self.prune(dry_run=False, auto=True)

    # Entry point --------------------------------------------------------------------------

    def parser(self) -> argparse.ArgumentParser:
        doc = self.doc
        place = self.provider.place
        top = argparse.ArgumentParser(prog=PROG, description=doc.split("\n\n")[0], epilog=doc.split("\n\n", 1)[1],
                                      formatter_class=argparse.RawDescriptionHelpFormatter)
        commands = top.add_subparsers(dest="action", required=True, metavar="{run,wait,status,log,stop,clean,prune}")
        begin = commands.add_parser("run", help=f"start a job in {place} job-<name> and return")
        begin.add_argument("name")
        begin.add_argument("--cwd", help="directory to run it in (default: here)")
        begin.add_argument("--keep-open", action="store_true",
                           help=f"keep the {place} open at the end (a login shell), whatever the exit")
        begin.add_argument("--notify", action="store_true",
                           help="emit a terminal notification on finish or failure (OSC 9 on Rex)")
        begin.add_argument("--workspace", metavar=self.provider.workspace_metavar, help=f"where to open the {place}")
        waiting = commands.add_parser("wait", help="wait for the first of the jobs to finish")
        waiting.add_argument("names", nargs="+")
        waiting.add_argument("--timeout-min", type=float, default=60)
        mode = waiting.add_mutually_exclusive_group()
        mode.add_argument("--foreground", action="store_true",
                          help="wait here and print the outcome (implied in Claude Code)")
        mode.add_argument("--thread", help="Codex thread to wake (default CODEX_THREAD_ID)")
        listing = commands.add_parser("status", help="list jobs and their state")
        listing.add_argument("names", nargs="*")
        listing.add_argument("--json", action="store_true")
        reading = commands.add_parser("log", help="print the end of a job's log")
        reading.add_argument("name")
        reading.add_argument("--lines", type=int, default=80, help="how many last lines (0: all)")
        end = commands.add_parser("stop", help=f"kill the jobs' process groups and close their {place}s")
        end.add_argument("names", nargs="+")
        tidy = commands.add_parser("clean", help=f"close finished jobs' {place}s and remove their files")
        tidy.add_argument("names", nargs="*")
        tidy.add_argument("--keep-files", action="store_true", help=f"only close the {place}s")
        expiry = commands.add_parser("prune", help="remove expired jobs (also run, at most hourly, by run and clean)")
        expiry.add_argument("--dry-run", action="store_true", help="list what would go, remove nothing")
        runner = commands.add_parser("runner")  # hidden: the job window's command
        runner.add_argument("name")
        runner.add_argument("--token", required=True)
        return top

    def main(self, argv: list[str]) -> int:
        top = self.parser()
        split = argv.index("--") if "--" in argv else len(argv)
        args = top.parse_args(argv[:split])
        args.command = argv[split + 1:]
        if args.action == "run" and not args.command:
            top.error("give the command after --")
        if args.action not in ("run", "runner") and args.command:
            top.error(f"{args.action} takes no command after --")
        for name in [getattr(args, "name", None), *(getattr(args, "names", None) or [])]:
            if name is not None and not NAME.fullmatch(name):
                top.error(f"{name!r}: a job name is lowercase kebab, at most 28 characters (the "
                          f"{self.provider.place} is job-<name>)")
        try:
            if args.action == "run":
                return self.run(args)
            if args.action == "runner":
                return Runner(self, args.name, args.token, args.command).run()
            if args.action == "wait":
                return self.wait(args, top)
            if args.action == "status":
                return self.status(args.names, args.json)
            if args.action == "log":
                return self.show_log(args.name, args.lines)
            if args.action == "stop":
                return self.stop(args.names)
            if args.action == "prune":
                return self.prune(args.dry_run)
            return self.clean(args.names, args.keep_files)
        except JobError as error:
            print(f"{PROG} {args.action}: {error}", file=sys.stderr)
            return 1
