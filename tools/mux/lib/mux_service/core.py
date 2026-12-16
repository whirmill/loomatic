"""mux-service's provider-neutral core: the command lifecycle, records and locks, the state texts, exits and respawn
backoff, readiness scanning, the lane a service runs for, the CLI parser and the `list` output (docs/mux.md,
mux-service).

ServiceCore runs over a provider (mux_provider.Provider: Rex or Herdr), the one interface to the multiplexer: the
service's pane is the provider's open_pane (or open_workspace for a new `services` workspace) labeled svc-<name>,
running the runner (mux_service/runner.py), followed with locate, checked with pane_busy, interrupted with
send_keys, read with capture and closed with close_pane. The entries (mux_rex/service.py: mux-service on Rex;
tools/mux/bin/herdr-service) build one ServiceCore(<their provider>, <their Entry>) and run its main: an Entry says
only the command's name, help and record directory. Everything else is here, the same on every provider:

- the lifecycle (ServiceCore.main): parsing and the name, command and --respawn checks; --machine (the whole
  command run on that machine's own mux-service over SSH, through the provider's saved machines); start (check_launch
  on --ready and --cwd, the record, then the pane, then the wait for the runner or its --ready line), restart (under
  the name's operation lock: stopped, then started again where it was pinned), stop (each name under its operation
  lock, a failure said and the next name stopped), list, the runner (`run`) and an older Herdr pane's hooks (runner.py);
  every ServiceError printed as `<prog> <action>: <message>`, exit 1;
- capabilities (docs/mux.md, Capability differences): `closed`, the hook a pane's state change runs (Herdr's laneguard
  plugin), needs the pane-state-hook capability: on a provider without it, it exits 69 naming the gap
  (mux_provider.require), never emulated; how the runner tells the user is the program-status capability (runner.py);
- the record directory (${XDG_STATE_HOME:-~/.local/state}/<the entry's path>/<name>.json, replaced atomically,
  read-modify-writes under one re-entrant `.lock`), the tuning knobs (MUX_SERVICE_STOP_S, FAST_S, BACKOFF_MAX_S,
  POLL_S), the exit bookkeeping (fast exits, the doubling respawn delay, health transitions), the `list` line, the
  restart's target workspace and the subcommands' options.
"""
from __future__ import annotations

import argparse
import contextlib
import fcntl
import json
import os
import re
import secrets
import shlex
import signal
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import mux_provider
import mux_shared
from mux_provider import Pane, Provider
from mux_shared import Capability

DEFAULT_WORKSPACE = "services"  # the dedicated workspace (Herdr) or session (Rex) services open in
NAME = re.compile(r"[a-z][a-z0-9-]{0,27}")
KNOBS = {"STOP_S": 15.0, "FAST_S": 60.0, "BACKOFF_MAX_S": 300.0, "POLL_S": 1.0}
# The output lines each --ready poll reads (an older herdr-service read 200 past its runner): `herdr pane read
# --lines` documents no upper bound, so the poll asks for no more than this; check_provider_smoke.py reads as many
# live through the provider (#211).
READY_LINES = 200
DEBUG_LINE = re.compile(r"^\s*(?:debug\d*:|\[?debug\]?[\s:]|DEBUG\b|\[DEBUG\])", re.I)

Record = dict[str, Any]


class ServiceError(Exception):
    """Shown to the user as `<prog> <action>: <message>`; `status` is a rex exit status, `code` a Herdr error
    code."""

    def __init__(self, message: str, status: int | None = None, code: str | None = None) -> None:
        super().__init__(message)
        self.status = status
        self.code = code


def clock(at: float) -> str:
    return time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(at))


def hhmmss(at: float | None = None) -> str:
    return time.strftime("%H:%M:%S", time.localtime(at))


def number(value: Any) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool)


# Records and locks --------------------------------------------------------------------------

class ReentrantLock:
    """An exclusive flock on one file of the record directory, re-entrant within a thread and exclusive across
    the process's threads (a runner's readiness watcher writes the record too)."""

    def __init__(self, directory: Callable[[], Path], filename: str) -> None:
        self.directory = directory
        self.filename = filename
        self.depth = threading.local()
        self.thread = threading.RLock()

    @contextlib.contextmanager
    def __call__(self) -> Iterator[None]:
        with self.thread:
            depth = getattr(self.depth, "n", 0)
            if depth:
                self.depth.n = depth + 1
                try:
                    yield
                finally:
                    self.depth.n = depth
                return
            directory = self.directory()
            directory.mkdir(parents=True, exist_ok=True)
            with open(directory / self.filename, "a") as handle:
                fcntl.flock(handle, fcntl.LOCK_EX)
                self.depth.n = 1
                try:
                    yield
                finally:
                    self.depth.n = 0


class Store:
    """A backend's service records: ${XDG_STATE_HOME:-~/.local/state}/<parts...>/<name>.json, each written as
    `dumps` renders it (atomically: mux_shared.replace_file)."""

    def __init__(self, parts: tuple[str, ...], dumps: Callable[[Record], str]) -> None:
        self.parts = parts
        self.dumps = dumps
        # One lock object per file: re-entrancy is counted on it, so every caller shares this store's.
        self.locked = ReentrantLock(self.record_dir, ".lock")
        self.locks: dict[str, ReentrantLock] = {}

    def record_dir(self) -> Path:
        return mux_shared.state_home().joinpath(*self.parts)

    def record_path(self, name: str) -> Path:
        return self.record_dir() / f"{name}.json"

    def read_record(self, name: str) -> Record | None:
        return mux_shared.read_json(self.record_path(name))

    def write_record(self, name: str, data: Record) -> None:
        path = self.record_path(name)
        path.parent.mkdir(parents=True, exist_ok=True)
        mux_shared.replace_file(path, self.dumps(data))

    def names(self) -> list[str]:
        """The recorded services, sorted."""
        directory = self.record_dir()
        return [path.stem for path in sorted(directory.glob("*.json"))] if directory.is_dir() else []

    def lock(self, filename: str) -> ReentrantLock:
        """Another re-entrant lock beside the records (a workspace or session lock)."""
        if filename not in self.locks:
            self.locks[filename] = ReentrantLock(self.record_dir, filename)
        return self.locks[filename]

    @contextlib.contextmanager
    def operation(self, name: str) -> Iterator[None]:
        """Serialize start/stop/restart for one name, without blocking hooks or other services."""
        directory = self.record_dir()
        directory.mkdir(parents=True, exist_ok=True)
        with open(directory / f".{name}.operation.lock", "a") as handle:
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise ServiceError(f"{name}: another start, stop or restart is in progress") from None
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


def compact_json(data: Record) -> str:
    return json.dumps(data)


def pretty_json(data: Record) -> str:
    return json.dumps(data, indent=2, sort_keys=True) + "\n"


# Texts ---------------------------------------------------------------------------------------

def exit_text(code: int) -> str:
    """`code N`, naming the signal when N is 128 + a signal (how a shell reports a command a signal ended)."""
    if code > 128:
        with contextlib.suppress(ValueError):
            return f"code {code} ({signal.Signals(code - 128).name})"
    return f"code {code}"


def last_line(text: str, token: str) -> str:
    """The service's last output line in `text`, preferring one that is not a debug line (`ssh -v`), without the
    lines that carry the token (the typed line, the runner's own lines)."""
    lines = [line.strip() for line in text.splitlines() if token not in line and line.strip()]
    real = [line for line in lines if not DEBUG_LINE.match(line)]
    line = (real or lines or [""])[-1]
    return line if len(line) <= 160 else line[:157] + "..."


def ready_after(lines: list[str], marker: str, seen: bool, pattern: re.Pattern[str],
                token: str) -> tuple[bool, bool]:
    """Scan a run's output for its --ready line: only lines after the run's marker count (older lines belong to
    an earlier run). (whether the marker was seen by now, whether the pattern matched)."""
    at = max((index for index, line in enumerate(lines) if marker in line), default=None)
    if at is not None:
        seen, lines = True, lines[at + 1:]
    elif not seen:
        return False, False
    return seen, any(pattern.search(line) for line in lines if token not in line)


def gone_state(data: Record) -> str:
    gone_at = data.get("gone_at")
    if isinstance(gone_at, (int, float)) and not isinstance(gone_at, bool):
        return f"gone (closed by hand at {clock(gone_at)})"
    return "gone"


def last_exit(data: Record) -> str:
    last = data.get("exit") or {}
    return f"last exit code {last['code']} at {clock(last['at'])}" if last else ""


def busy_state(data: Record, *, starting_note: bool = False) -> str:
    """A service whose command (or its respawn wait) holds the pane: down and waiting, or running."""
    code = last_exit(data)
    next_run = data.get("next_run_at")
    if isinstance(next_run, (int, float)) and next_run > time.time():
        return f"down, respawn in {next_run - time.time():.0f} s (backoff {data.get('delay', 0):g} s; {code})"
    state = "running"
    if data.get("health") == "down":
        state += ", not ready again yet"
    elif starting_note and data.get("health") == "starting":
        state += ", not ready yet"
    if data.get("respawn"):
        state += f" (respawn after {data['respawn']:g} s" + (f"; {code}" if code else "") + ")"
    return state


def idle_state(data: Record) -> str:
    """A service whose pane is back at its shell."""
    last = data.get("exit") or {}
    detail = f"code {last['code']} at {clock(last['at'])}, shell idle" if last else "shell idle"
    if data.get("health") == "interrupted":
        detail += ", interrupted by hand (Ctrl-C)"
    return f"exited ({detail})"


def match_workspace(rows: Iterable[Record], target: str, key: str) -> tuple[str | None, str | None]:
    """Match `target` by ID (`key`) first, then label; (ID, label) or (None, None)."""
    rows = list(rows)
    for row in rows:
        wid = row.get(key)
        if wid and str(wid) == target:
            label = row.get("label")
            return str(wid), (str(label) if label else None)
    for row in rows:
        wid = row.get(key)
        if wid and row.get("label") == target:
            return str(wid), str(row["label"])
    return None, None


def machine_option(word: str) -> bool:
    """Whether an option word is --machine, as argparse reads it: by any unique prefix (--m, --mach, ...; no other
    option of these actions starts with --m), with its value after `=` or as the next word."""
    name = word.partition("=")[0]
    return len(name) >= 3 and "--machine".startswith(name)


def remote_args(argv: list[str], lane: str | None) -> list[str]:
    """The command line to run on the machine --machine names: every --machine dropped (abbreviated or not, so the
    remote runs it there and makes no second hop) and, from a lane (`lane`: its name), the hidden --lane-guard on
    start and restart, so the remote runs the command with that lane's markers there (an older remote, which does
    not know the option, refuses to start it). Its name only."""
    split = argv.index("--") if "--" in argv else len(argv)
    options, command = argv[:split], argv[split:]
    stripped: list[str] = []
    index = 0
    while index < len(options):
        if machine_option(options[index]):
            index += 1 if "=" in options[index] else 2
            continue
        stripped.append(options[index])
        index += 1
    if lane is not None and stripped[:1] in (["start"], ["restart"]):
        stripped.append(f"--lane-guard={lane or mux_shared.UNNAMED_LANE}")
    return [*stripped, *command]


def given_lane(args: argparse.Namespace) -> dict[str, str] | None:
    """The lane --lane-guard names (a caller in a lane on another machine); --lane-allow, which an older caller
    sends, is ignored."""
    if getattr(args, "lane_guard", None) is None:
        return None
    return {"name": args.lane_guard}


@dataclass
class Exit:
    """What one recorded exit means: the health before it, whether it runs again and after how long."""

    was: str
    again: bool
    delay: float
    fast: bool




# The entry: what differs between the two commands that run this core --------------------------------------

@dataclass(frozen=True)
class Entry:
    """One command running this core over its provider (mux-service on Rex, herdr-service on Herdr): its name, help,
    record directory and record format, the file its runner runs, and its option help. Presentation and layout
    only: every step of the lifecycle is ServiceCore's, over the provider."""

    prog: str  # the command users type: mux-service | herdr-service
    doc: str
    runner: Path  # the file the service's pane runs as its runner (`<runner> run <name> --token T -- <command>`)
    state_parts: tuple[str, ...]  # the record directory under XDG_STATE_HOME
    pretty: bool = True  # records indented (Rex) or on one line (Herdr)
    start_workspace_help: str = ""
    restart_workspace_help: str = ""
    machine_help: str = ""
    remote_backend: bool = False  # --machine runs the remote command with MUX_BACKEND=<provider> (mux-service)
    legacy_hooks: bool = False  # herdr-service: the hooks of panes started before the generic runner (runner.py)


def service_error(message: str, code: str | None = None) -> ServiceError:
    """The provider's error factory: a ServiceError with the multiplexer's code (mux_provider.code_of)."""
    return ServiceError(message, code=code)


def provider(name: str) -> Provider:
    """mux-service's provider `name` (its seam: MUX_SERVICE_REX on Rex), raising ServiceError."""
    return mux_provider.provider(name, "mux-service", service_error)


# What a stopped record keeps: the launch specification `restart` starts again, and the run's token.
LAUNCH_SPEC = ("backend", "cwd", "command", "ready", "timeout_s", "respawn", "session_id", "workspace_id",
               "session_label", "workspace_override", "lane", "machine", "token")
START_S = 30.0  # without --ready, how long `start` waits for the runner to begin
LSTART_TOLERANCE_S = 2
DETACHED = "running, detached"
HOST_HINTS = {  # how a saved machine is added, in --machine's refusal (the user's step)
    "rex": "no Rex host {label!r} (rex hosts); adding one is the user's: rex hosts add {label} ssh://USER@HOST",
    "herdr": ("no saved Herdr machine {label!r} (herdr machine list); saving one is the user's: herdr machine add "
              "<ssh-target> --label {label}"),
}


def record_timestamp(data: Record) -> float | None:
    """Numeric `run_started_at` or `started_at` from a record, else None."""
    for key in ("run_started_at", "started_at"):
        value = data.get(key)
        if isinstance(value, (int, float)) and not isinstance(value, bool):
            return float(value)
    return None


def runner_alive(data: Record) -> bool:
    """True when the recorded runner is still alive with the same identity (pid + start time).

    A reused PID with a different start time (outside ±2 s NTP/btime tolerance) returns False. For legacy
    records without `runner_started`, a live process started more than 2 s after `run_started_at` or
    `started_at` is treated as a reused PID. False once `shell_pid` is recorded."""
    if data.get("shell_pid"):
        return False
    pid = data.get("runner_pid")
    if not isinstance(pid, int) or isinstance(pid, bool) or pid <= 0:
        return False
    alive, current = mux_shared.pid_identity(pid)
    if not alive:
        return False
    recorded = data.get("runner_started")
    cur_ts = mux_shared.parse_lstart(current)
    if recorded and current:
        rec_ts = mux_shared.parse_lstart(recorded)
        if cur_ts is not None and rec_ts is not None:
            return abs(cur_ts - rec_ts) <= LSTART_TOLERANCE_S
        return current == recorded
    if not recorded and cur_ts is not None:
        record_ts = record_timestamp(data)
        if record_ts is not None and cur_ts > record_ts + LSTART_TOLERANCE_S:
            return False
    return True


def launch_spec(data: Record) -> Record:
    """What a record starts again from: its own fields, or its retry_spec while it keeps one (the previous record's
    spec, kept by a start until it succeeds: `restart` and `stop` after a failed start go back to it)."""
    spec = data.get("retry_spec")
    return spec if isinstance(spec, dict) else data


def stopped_record(data: Record) -> Record:
    """A stopped record: the launch specification of `data` (its retry_spec while it keeps one)."""
    spec = launch_spec(data)
    kept = {key: spec[key] for key in LAUNCH_SPEC if key in spec}
    if "token" in data:
        kept["token"] = data["token"]
    return {**kept, "stopped_at": time.time()}


# The core ---------------------------------------------------------------------------------------------------

class ServiceCore:
    """mux-service over one provider (mux_provider.Provider): the whole lifecycle, the same on every provider.

    The service runs in a pane labeled svc-<name> (a Rex window, a Herdr tab) that the provider opens running this
    command's runner (runner.py): the runner records its PID and pane, runs the command, watches its --ready line,
    respawns it and tells the user, then leaves a login shell in the pane. Its record lives under the entry's
    state directory; the pane's IDs are the provider's own keys (id_keys: the pane's first, its workspace's last).
    How the user is told is the program-status capability: a provider that shows a program's status (Rex) gets the
    runner's state there (and an OSC 9 notice on a failure), one that does not (Herdr) a notification on every
    transition."""

    def __init__(self, provider: Provider, entry: Entry) -> None:
        self.provider = provider
        self.entry = entry
        self.prog = entry.prog
        self.store = Store(entry.state_parts, pretty_json if entry.pretty else compact_json)
        self.pane_key = provider.id_keys[0]
        self.workspace_key = provider.id_keys[-1]
        self.workspace_noun = provider.workspace_metavar.lower()  # session | workspace
        # Workspace lookup and creation, and the starts that use them, run one at a time.
        self.workspace_locked = self.store.lock(f".{self.workspace_noun}.lock")
        machine = os.environ.get("MUX_SERVICE_MACHINE") or None  # set by --machine on the caller's side
        self.machine = machine
        self.via_machine = f" --machine {machine}" if machine else ""

    # Knobs: MUX_SERVICE_* on every provider ---------------------------------------------------------------

    @staticmethod
    def knob(name: str) -> float:
        value = os.environ.get(f"MUX_SERVICE_{name}")
        if value:
            try:
                return float(value)
            except ValueError:
                raise ServiceError(f"MUX_SERVICE_{name}={value!r} is not a number") from None
        return KNOBS[name]

    @staticmethod
    def knobs_set() -> list[str]:
        return [name for name in KNOBS if os.environ.get(f"MUX_SERVICE_{name}")]

    # Records ------------------------------------------------------------------------------------------------

    def stopping(self, data: Record) -> bool:
        """A `stop` marked this service within its grace period (a stop that died leaves a stale mark)."""
        at = data.get("stopping_at")
        return isinstance(at, (int, float)) and time.time() - at < self.knob("STOP_S") + 30

    def active_token(self, data: Record | None, token: str) -> bool:
        """This run's record, neither stopped, gone nor being stopped."""
        return bool(data and data.get("token") == token and not data.get("stopped_at") and not data.get("gone_at")
                    and not self.stopping(data))

    def respawn_delay(self, data: Record, fast: bool) -> float:
        """--respawn SECONDS after a run that lasted FAST_S, else doubling per fast exit in a row up to the cap."""
        base = float(data["respawn"])
        if not fast:
            return base
        return min(max(self.knob("BACKOFF_MAX_S"), base), base * 2 ** max(0, int(data.get("fast_exits") or 1) - 1))

    def backoff_cap(self, data: Record) -> float:
        return max(self.knob("BACKOFF_MAX_S"), float(data["respawn"]))

    def record_exit(self, data: Record, code: int, now: float, *, interrupted: bool, respawn: bool,
                    backoff: bool = True) -> Exit:
        """Count this exit into `data` (fast exits, health, down_at, the next run); with `respawn` and a --respawn
        record not interrupted it runs again, after the backoff delay (`backoff`) or the fixed --respawn."""
        run_start = float(data.get("run_started_at") or now)
        fast = now - run_start < self.knob("FAST_S")
        data["fast_exits"] = int(data.get("fast_exits") or 0) + 1 if fast else 0
        data["exits"] = int(data.get("exits") or 0) + 1
        data["exit"] = {"code": code, "at": now}
        was = data.get("health") or "up"  # a record from before health was kept
        if was == "down" and not fast:
            was = "up"  # it ran a while, even if its --ready line was not seen again: this exit is news
        data["health"] = "interrupted" if interrupted else "down"
        if data["health"] != was:
            data["down_at"] = now
        again = respawn and bool(data.get("respawn")) and not interrupted
        delay = (self.respawn_delay(data, fast) if backoff else float(data["respawn"])) if again else 0.0
        if again:
            data["run_started_at"] = now + delay
            if backoff:
                data["next_run_at"], data["delay"] = now + delay, delay
        return Exit(was, again, delay, fast)

    def set_stopping(self, name: str, on: bool, token: str | None = None) -> Record | None:
        """Mark the service as being stopped, or clear the mark; with `token`, only on that run's record (a stop
        that failed never clears a newer start's)."""
        with self.store.locked():
            data = self.store.read_record(name)
            if data is None or (token is not None and data.get("token") != token):
                return None
            if on:
                data["stopping_at"] = time.time()
            else:
                data.pop("stopping_at", None)
            self.store.write_record(name, data)
            return data

    def mark_stopped(self, name: str, data: Record) -> None:
        """Keep the stopped record (its launch specification) of this run, unless a newer start replaced it."""
        with self.store.locked():
            current = self.store.read_record(name)
            if current is None or current.get("token") == data.get("token"):
                self.store.write_record(name, stopped_record(current or data))

    def mark_up(self, name: str, accept: Callable[[Record], bool]) -> tuple[str | None, Record] | None:
        """Record the service up when `accept` takes its record and it is not up already: (its health before,
        the record), else None."""
        with self.store.locked():
            data = self.store.read_record(name)
            if not data or not accept(data) or data.get("health") == "up":
                return None
            was = data.get("health")
            data["health"], data["up_at"] = "up", time.time()
            self.store.write_record(name, data)
        return was, data

    def header(self, data: Record, run: int, at: float, stop: str, restart: str) -> list[str]:
        """What the runner prints before each run of the command: the run, its start, cwd and command, the restart
        policy and the stop command. The command's own I/O stays its terminal's."""
        if data.get("respawn"):
            policy = (f"respawns {float(data['respawn']):g} s after each exit (doubling up to "
                      f"{self.backoff_cap(data):g} s while it exits within {self.knob('FAST_S'):g} s); a Ctrl-C by "
                      f"hand ends it")
        else:
            policy = f"runs once, no respawn (start it again: {restart})"
        return [f"started {clock(at)} (run {run}) in {data.get('cwd') or os.getcwd()}",
                f"command: {shlex.join(str(word) for word in data.get('command') or [])}",
                f"restart policy: {policy}", f"stop: {stop}"]

    def via(self, data: Record) -> str:
        """What hints append for a service started with --machine (on that machine, naming it)."""
        return f" --machine {data['machine']}" if data.get("machine") else ""

    # Its pane, through the provider -------------------------------------------------------------------------

    @staticmethod
    def label(name: str) -> str:
        return f"svc-{name}"

    def ids_of(self, data: Record) -> dict[str, Any]:
        """The pane's recorded IDs (the provider's keys, Herdr's pane_pid; a Herdr record from before the generic
        runner keeps its shell as pane_shell [pid, start])."""
        ids = {key: data[key] for key in self.provider.id_keys if data.get(key)}
        pid = data.get("pane_pid")
        shell = data.get("pane_shell")
        if pid is None and isinstance(shell, list) and shell and isinstance(shell[0], int):
            pid = shell[0]
        if pid is not None:
            ids["pane_pid"] = pid
        return ids

    def where_now(self, name: str, data: Record) -> dict[str, Any] | None:
        """Where the recorded pane is now (provider.locate: None once it is gone or no longer the service's). A pane
        the provider found at new IDs (herdr-layout moved it) is recorded there, while the record is still this
        run's; `data` follows."""
        if not data.get(self.pane_key):
            return None
        found = self.provider.locate(self.ids_of(data), self.label(name))
        if not found or not self.legacy_shell_holds(data, str(found[self.pane_key])):
            return None
        moved = {key: found[key] for key in self.provider.id_keys if found.get(key) and found[key] != data.get(key)}
        if moved:
            with self.store.locked():
                current = self.store.read_record(name)
                if current and current.get("token") == data.get("token"):
                    current.update(moved)
                    self.store.write_record(name, current)
            data.update(moved)
        return found

    def legacy_shell_holds(self, data: Record, pane: str) -> bool:
        """A pane an older herdr-service started is the service's only while its shell is the one recorded, by PID
        and start time (`pane_shell`: a PID the system reused started later); a record without it is the provider's
        to judge. ServiceError when the start time cannot be read while the pane lives (one that closed meanwhile,
        its shell with it, is not the service's: False, as herdr-service's shell_identity said)."""
        shell = data.get("pane_shell")
        if not (isinstance(shell, list) and len(shell) == 2 and isinstance(shell[0], int)):
            return True
        try:
            done = subprocess.run(["ps", "-p", str(shell[0]), "-o", "lstart="], capture_output=True, text=True,
                                  timeout=5, env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})
        except (OSError, subprocess.TimeoutExpired) as error:
            raise ServiceError(f"cannot verify shell identity for {pane}: {error}") from None
        started = done.stdout.strip()
        if done.returncode != 0 or mux_shared.parse_lstart(started) is None:
            if not self.provider.pane_alive(pane):
                return False
            raise ServiceError(f"cannot verify shell identity for {pane}; inspect it before retrying")
        return started == shell[1]

    def tail(self, pane: str | None, lines: int = 15) -> str:
        """The pane's last non-blank output lines; empty when it cannot be read."""
        try:
            return self.tail_strict(pane, lines)
        except ServiceError:
            return ""

    def tail_strict(self, pane: str | None, lines: int = 15) -> str:
        """tail(), the provider's error when the pane cannot be read."""
        if not pane:
            return ""
        text = self.provider.capture(pane, lines)
        return "\n".join([line.rstrip() for line in text.splitlines() if line.strip()][-lines:])

    def busy(self, pane: str, data: Record) -> bool:
        """True while the runner (and so the service, or its respawn wait) holds the pane.

        Record first: `shell_pid`, `stopped_at`, `gone_at`, or a dead recorded `runner_pid` mean it is not busy, a
        live recorded runner that it is, without asking the provider; without a recorded runner (a pane whose
        runner has not begun, a Herdr pane started before the generic runner) the provider says whether a program
        holds its foreground."""
        if data.get("shell_pid") or data.get("stopped_at") or data.get("gone_at"):
            return False
        if data.get("runner_pid"):
            return runner_alive(data)
        return self.provider.pane_busy(pane)

    def state_of(self, name: str, data: Record) -> tuple[str, bool]:
        """This record's state from its own pane, and whether the pane is open."""
        if data.get("stopped_at"):
            return "stopped", False
        found = self.where_now(name, data)
        if not found:
            gone = gone_state(data)
            if gone != "gone":
                return gone, False
            if runner_alive(data):  # the pane left its workspace (detached), not closed: the service still runs
                return (f"{DETACHED} ({self.provider.label} no longer finds {self.provider.pane_noun} "
                        f"{data.get(self.pane_key)}; runner pid {data.get('runner_pid')} still runs)"), False
            return "gone", False
        if self.stopping(data):
            return "stopping", True
        if self.busy(str(found[self.pane_key]), data):
            return busy_state(data, starting_note=True), True
        return idle_state(data), True

    def read_command(self, data: Record) -> str:
        """The command that reads the service's pane, for a refusal."""
        pane = Pane(data.get(self.pane_key), None, data.get(self.provider.id_keys[1]) if len(self.provider.id_keys) > 2
                    else None, data.get(self.workspace_key))
        return self.provider.read_hint(pane, str(data.get(self.workspace_key) or ""))[1]

    # The lifecycle ------------------------------------------------------------------------------------------

    def main(self, argv: list[str]) -> int:
        """The command line of `mux-service` (`herdr-service`) on this provider: the exit status."""
        top, args, extra = self.parse(argv)
        if extra:  # a newer line's hook arguments (`exited`): an unknown protocol
            args.proto = max(getattr(args, "proto", 1), 3)
        self.check_names(top, getattr(args, "names", None) or ([args.name] if getattr(args, "name", None) else []))
        if args.action in ("start", "run") and not args.command:
            top.error("give the command after --")
        if args.action == "start":
            self.check_respawn(top, args)
        try:
            if getattr(args, "machine", None):
                return self.on_machine(args.machine, argv)
            if args.action == "start":
                return self.start(args)
            if args.action == "restart":
                return self.restart(args.name, args.workspace, given_lane(args))
            if args.action == "stop":
                return self.stop(args.names)
            if args.action == "list":
                return self.list_services()
            if args.action == "closed":
                mux_provider.require(self.provider, Capability.PANE_STATE_HOOK, f"{self.prog} closed", prog=self.prog)
                return self.closed(args.pane, args.name, args.token)
            from mux_service import runner  # the pane's side: the runner and the hooks of older panes

            return runner.hidden(self, args)
        except ServiceError as error:
            print(f"{self.prog} {args.action}: {error}", file=sys.stderr)
            return 1

    def machine_route(self, label: str) -> tuple[str, list[str]]:
        """--machine LABEL: (the SSH target of the provider's saved machine, the variables the remote command runs
        with, `NAME=value`)."""
        listing = self.provider.list_hosts()
        kind = mux_provider.HOST_KINDS.get(self.provider.name, "saved machine")
        if listing.status != "listed":
            raise ServiceError(listing.error or f"cannot list the saved {kind}s ({listing.command})")
        host = next((host for host in listing.hosts if label in (host.name, host.id)), None)
        if host is None:
            host = next((host for host in listing.hosts if host.name.lower() == label.lower()), None)
        if host is None:
            hint = HOST_HINTS.get(self.provider.name, "no saved machine {label!r} ({command})")
            raise ServiceError(hint.format(label=label, command=listing.command))
        if not host.enabled:
            raise ServiceError(f"the {kind} {host.name} is disabled ({listing.command}; enabling it is the user's)")
        if not host.ssh_target:
            endpoints = re.search(r"\(endpoints: (.*)\)$", host.unusable or "")
            detail = (f"has no usable ssh:// endpoint ({endpoints.group(1)})" if endpoints
                      else f"is not usable ({host.unusable or 'no SSH target'})")
            raise ServiceError(f"the {kind} {host.name} {detail}: {self.prog} --machine runs over SSH")
        env = [f"MUX_BACKEND={self.provider.name}"] if self.entry.remote_backend else []
        return host.ssh_target, [*env, f"MUX_SERVICE_MACHINE={host.name}"]

    def on_machine(self, label: str, argv: list[str]) -> int:
        """Run this command on machine `label`'s own mux-service over SSH: every --machine dropped (no second hop)
        and, from a lane, --lane-guard with its name (remote_args)."""
        target, env = self.machine_route(label)
        remote = ["env", *env, self.prog, *remote_args(argv, mux_shared.lane_caller())]
        # No timeout: the remote command is the user's (a start's --ready wait, a stop's grace period), so a held
        # stream on an SSH connection of its own, one call per command anyway.
        try:
            return mux_shared.ssh_run(target, remote, label=label, held=True).returncode
        except mux_shared.SshError as error:  # ssh could not start, or zsh is missing there
            raise ServiceError(str(error)) from None

    def restart(self, name: str, workspace: str | None, given: dict | None = None) -> int:
        """Restart a recorded service under its operation lock: stopped when it runs, then started again where
        restart_target says, for the caller's lane, else `given`, else the recorded one."""
        with self.store.operation(name):
            data = self.store.read_record(name)
            if data is None:
                raise ServiceError(f"{name} was not started by {self.prog}; start it with {self.prog} start")
            spec = launch_spec(data)
            found = self.restart_target(name, workspace, spec.get(self.workspace_key),
                                        bool(spec.get("workspace_override")))
            if (self.where_now(name, data) or runner_alive(data)) and self.stop_one(name):
                raise ServiceError(f"{name} did not stop, so it was not restarted")
            args = argparse.Namespace(name=name, cwd=spec["cwd"], ready=spec.get("ready"),
                                      timeout_s=spec.get("timeout_s") or 60, respawn=spec.get("respawn"),
                                      workspace=found[0] if found else None, command=spec["command"],
                                      lane=given or spec.get("lane"))
            return self.launch(args)

    def stop(self, names: list[str]) -> int:
        """Stop each service under its operation lock; one that cannot be is said on stdout and the rest go on.
        0 when every one is stopped, else 1."""
        failed = 0
        for name in names:
            try:
                with self.store.operation(name):
                    failed |= self.stop_one(name)
            except ServiceError as error:
                print(error)
                failed = 1
        return failed

    # Starting -----------------------------------------------------------------------------------------------

    @staticmethod
    def check_launch(ready: str | None, cwd: str) -> Path:
        """A start's --ready (a valid regex) and --cwd (a directory, which a multiplexer may otherwise open in the home
        directory without an error), checked before anything is created: the resolved cwd."""
        if ready:
            try:
                re.compile(ready)
            except re.error as error:
                raise ServiceError(f"--ready {ready!r} is not a valid regex: {error}") from None
        path = Path(cwd).expanduser().resolve()
        if not path.is_dir():
            raise ServiceError(f"--cwd {path} is not a directory")
        return path

    @staticmethod
    def start_lane(args: argparse.Namespace) -> dict | None:
        """The lane this start runs its command for (mux_shared.service_lane): the caller's, else the one given (a
        restart's recorded lane, or --lane-guard from a caller on another machine; --lane-allow, from an older
        caller, is never trusted)."""
        given = getattr(args, "lane", None)
        if given is None:
            given = given_lane(args)
        return mux_shared.service_lane(given)

    def find_workspace(self, target: str) -> tuple[str | None, str | None]:
        """(ID, label) of the workspace `target` names, by ID first, then label; (None, None) for none."""
        rows = [{"id": key, "label": label or None} for key, label in self.provider.workspaces().items()]
        return match_workspace(rows, target, "id")

    def restart_target(self, name: str, workspace: str | None, pinned: str | None,
                       override: bool) -> tuple[str, str | None] | None:
        """Where a restart opens the service: the --workspace given, else the one it was pinned to (`override`),
        as (ID, label); None for the default workspace (`--workspace services` unpins it). One that no longer
        exists is an error, before anything is stopped."""
        default = workspace == DEFAULT_WORKSPACE  # unpins it: created when missing, like a plain start
        if workspace is not None and not default:
            target: str | None = workspace
        elif override and not default:
            target = pinned
        else:
            return None
        found, label = self.find_workspace(target) if target else (None, None)
        if not found:
            hint = "a current session ID or label" if self.workspace_noun == "session" else "a current workspace ID"
            raise ServiceError(f"{name}: {self.workspace_noun} {target!r} no longer exists; pass --workspace with {hint}")
        return found, label

    def runner_argv(self, name: str, token: str, command: list[str]) -> list[str]:
        return [sys.executable, "-B", str(self.entry.runner), "run", name, "--token", token, "--", *command]

    def runner_env(self) -> dict[str, str]:
        """The runner's environment: the provider's CLI, where the records are, and the knobs set."""
        env = dict(self.provider.child_env())
        if os.environ.get("XDG_STATE_HOME"):
            env["XDG_STATE_HOME"] = os.environ["XDG_STATE_HOME"]
        for name in self.knobs_set():
            env[f"MUX_SERVICE_{name}"] = f"{self.knob(name):g}"
        return env

    def start(self, args: argparse.Namespace) -> int:
        with self.store.operation(args.name):
            return self.launch(args)

    def launch(self, args: argparse.Namespace) -> int:
        """Start the service (under its operation lock: `start`, or `restart` after its stop): the record first, then
        its pane (in the dedicated `services` workspace unless --workspace names one), then the wait for its runner."""
        name, prog, noun = args.name, self.prog, self.provider.pane_noun
        lane = self.start_lane(args)
        # A multiplexer may open a pane whose directory does not exist in your home directory: checked first.
        cwd = self.check_launch(args.ready, args.cwd)
        explicit = None if args.workspace == DEFAULT_WORKSPACE else args.workspace  # "services": the unpinned default
        token = secrets.token_hex(4)
        label = self.label(name)
        with self.workspace_locked():
            old = self.store.read_record(name)
            if old:
                state, open_ = self.state_of(name, old)
                if open_ or runner_alive(old):
                    detail = state if open_ else f"runner pid {old.get('runner_pid')} still alive"
                    raise ServiceError(f"{name} already has {noun} {old.get(self.pane_key)} ({detail}); restart it: "
                                       f"{prog} restart {name}{self.via_machine}, or stop it: {prog} stop "
                                       f"{name}{self.via_machine}")
            # The previous gone/stopped record (and its restart spec) stays until the new one replaces it below,
            # and is put back if the pane cannot be opened.
            if explicit:
                workspace, workspace_label = self.find_workspace(explicit)
                if workspace is None:
                    workspace, workspace_label = explicit, None
            else:
                workspace, _ = self.find_workspace(DEFAULT_WORKSPACE)
                workspace_label = DEFAULT_WORKSPACE
            stray = next((pane for pane in self.provider.list_panes() if pane.label == label), None)
            if stray:
                what, read = self.provider.read_hint(stray, stray.workspace_id or str(workspace or ""))
                raise ServiceError(f"{what} is labeled {label} but {prog} has no record of it (left over or started "
                                   f"by hand); read it ({read}) and close it yourself, then start again")
            now = time.time()
            data: Record = {"backend": self.provider.name, **{key: None for key in self.provider.id_keys[:-1]},
                            self.workspace_key: workspace, "session_label": workspace_label, "cwd": str(cwd),
                            "command": args.command, "ready": args.ready, "timeout_s": args.timeout_s,
                            "respawn": args.respawn, "token": token, "started_at": now, "run_started_at": now,
                            "health": "starting"}
            if explicit:
                data["workspace_override"] = True
            if lane is not None:
                data["lane"] = lane  # the runner runs the command with the lane's markers
            if old:
                # Until this start succeeds, `restart` and `stop` go back to the previous spec (as herdr-service
                # did): a start that is not ready, or whose runner does not begin, keeps it.
                previous = launch_spec(old)
                data["retry_spec"] = {key: previous[key] for key in LAUNCH_SPEC if key in previous and key != "token"}
            data["machine"] = self.machine  # started through --machine (else None): its hints name that machine
            with self.store.locked():
                self.store.write_record(name, data)
            argv, env = self.runner_argv(name, token, args.command), self.runner_env()
            try:
                if workspace is None:
                    ids = self.provider.open_workspace(DEFAULT_WORKSPACE, label, cwd, argv, env)
                else:
                    try:
                        ids = self.provider.open_pane(workspace, label, cwd, argv, env)
                    except ServiceError as error:
                        if explicit or mux_provider.code_of(error) != mux_provider.WORKSPACE_GONE:
                            raise
                        ids = self.provider.open_workspace(DEFAULT_WORKSPACE, label, cwd, argv, env)
            except ServiceError:
                with self.store.locked():
                    current = self.store.read_record(name)
                    if current and current.get("token") == token:
                        if old:
                            self.store.write_record(name, old)
                        else:
                            self.store.record_path(name).unlink(missing_ok=True)
                raise
            self.store.update(name, token, **{key: value for key, value in ids.items() if value})
            data.update(ids)
        where = f"{name}: {self.placement(data)}; stop with: {prog} stop {name}{self.via_machine}"
        self.wait_started(name, token, args, where)
        with self.store.locked():  # started: its own spec is the one to start again
            current = self.store.read_record(name)
            if current and current.get("token") == token and current.pop("retry_spec", None) is not None:
                self.store.write_record(name, current)
        respawn = f"; respawns {args.respawn:g} s after each exit" if args.respawn else ""
        print(f"started {where}{respawn}")
        return 0

    def placement(self, data: Record) -> str:
        """Where the service's pane is, in words: its workspace, place and pane (session S, window W, block B)."""
        keys = self.provider.id_keys
        parts = [f"{self.workspace_noun} {data.get(self.workspace_key)}"]
        if len(keys) > 2:
            parts.append(f"{self.provider.place} {data.get(keys[1])}")
        parts.append(f"{self.provider.pane_noun} {data.get(self.pane_key)}")
        return ", ".join(parts)

    def wait_started(self, name: str, token: str, args: argparse.Namespace, where: str) -> None:
        """With --ready, until the runner marks it up; without, until the runner begins. Exits and a closed pane end
        the wait at once."""
        limit = args.timeout_s if args.ready else min(args.timeout_s, START_S)
        deadline = time.monotonic() + limit
        next_check = 0.0
        while True:
            data = self.store.read_record(name)
            if not data or data.get("token") != token:
                raise ServiceError(f"{name}: its record was replaced or removed while it started")
            pane = data.get(self.pane_key)
            if args.ready and data.get("health") == "up":
                return
            if not args.ready and data.get("runner_pid"):
                return
            if data.get("exits"):
                code = (data.get("exit") or {}).get("code")
                raise ServiceError(f"{name} exited before it was ready (exit code {code}). {where}\n"
                                   f"{self.tail(pane)}")
            now = time.monotonic()
            if now >= next_check:
                if not self.where_now(name, data):
                    raise ServiceError(f"{name}: its {self.provider.place} closed before it was ready. {where}")
                next_check = now + 1.0
            if now >= deadline:
                pane = data.get(self.pane_key)
                if not args.ready:
                    raise ServiceError(f"{name}: its runner did not begin within {limit:g} s. {where}\n"
                                       f"{self.tail(pane)}")
                running = self.where_now(name, data) and self.busy(str(pane), data)
                state = "it is still running" if running else "it is not running"
                raise ServiceError(f"{name} not ready after {limit:g} s; {state}. {where}\n{self.tail(pane)}")
            time.sleep(0.1)

    # Stopping -----------------------------------------------------------------------------------------------

    def require_own(self, name: str, token: object) -> Record:
        """The record, while it is still this run's (a stop acts on its own run only)."""
        data = self.store.read_record(name) or {}
        if data.get("token") != token:
            raise ServiceError(f"its record changed during stop (a newer start?); run {self.prog} list")
        return data

    def wait_until_idle(self, name: str, pane: str, token: object = None) -> bool:
        """True once the runner ended (record first: `stopped_at`/`gone_at`/`shell_pid` or a dead recorded
        `runner_pid`, no provider call; a 1 s provider probe only when no `runner_pid` was ever recorded, of the pane
        where it is now: herdr-layout may move it meanwhile) within MUX_SERVICE_STOP_S. The provider's error once the
        record is no longer this run's."""
        deadline = time.monotonic() + self.knob("STOP_S")
        next_probe = 0.0
        while True:
            data = self.require_own(name, token)
            if data.get("stopped_at") or data.get("gone_at") or data.get("shell_pid"):
                return True
            if not runner_alive(data):
                if data.get("runner_pid"):
                    return True
                now = time.monotonic()
                if now >= next_probe:
                    found = self.where_now(name, data)
                    if not found or not self.provider.pane_busy(str(found[self.pane_key])):
                        return True
                    next_probe = now + 1.0
            left = deadline - time.monotonic()
            if left <= 0:
                return False
            time.sleep(min(0.1, left))

    def stop_one(self, name: str) -> int:
        """Stop one service (under its operation lock); 0 when it is stopped, 1 when not (said on stdout).

        It marks the service as stopping (so its exit is quiet), sends Ctrl-C, waits up to STOP_S for the runner to
        end, then closes the pane and verifies it is gone; it never marks the record stopped while the recorded
        runner is alive or the pane is not verified gone, and keeps a stopped record with the launch
        specification."""
        noun = self.provider.pane_noun
        data = self.store.read_record(name)  # the record first, before any provider call
        if data is None:
            print(f"{name}: not started by {self.prog}")
            return 1
        pane = data.get(self.pane_key)
        alive = runner_alive(data)
        closed = f", {noun} {pane} closed" if pane else ""
        if data.get("stopped_at") and not pane and not alive:
            print(f"{name}: already stopped")
            return 0
        if data.get("gone_at") and not alive:
            self.mark_stopped(name, data)
            print(f"{name}: stopped{closed}")
            return 0
        already_idle = (bool(data.get("shell_pid")) or (bool(data.get("stopped_at")) and not alive)
                        or (bool(data.get("runner_pid")) and not alive))
        if not already_idle:
            # Marked first, so the runner stays quiet about this deliberate stop.
            marked = self.set_stopping(name, True)
            if marked is None:
                print(f"{name}: not started by {self.prog}")
                return 1
            data = marked
        try:
            found = self.where_now(name, data)
            if found:
                pane = str(found[self.pane_key])
                closed = f", {noun} {pane} closed"
                if not already_idle and self.busy(pane, data):
                    self.require_own(name, data.get("token"))
                    self.provider.send_keys(pane, "ctrl+c")
                    if not self.wait_until_idle(name, pane, data.get("token")):
                        self.set_stopping(name, False, data.get("token"))
                        print(f"{name}: still running in {pane} after Ctrl-C; inspect it ({self.read_command(data)})")
                        return 1
                    # Where the wait found it last (where_now records a move): closed there, not at an older ID.
                    pane = str(self.require_own(name, data.get("token")).get(self.pane_key) or pane)
                    closed = f", {noun} {pane} closed"
                self.require_own(name, data.get("token"))
                with contextlib.suppress(ServiceError):
                    self.provider.close_pane(pane)
                self.require_own(name, data.get("token"))
                if self.where_now(name, self.store.read_record(name) or data):
                    if not already_idle:
                        self.set_stopping(name, False, data.get("token"))
                    print(f"{name}: {noun} {pane} is still open")
                    return 1
            latest = self.store.read_record(name) or data
            if runner_alive(latest):
                if not already_idle:
                    self.set_stopping(name, False, data.get("token"))
                pid = latest.get("runner_pid")
                print(f"{name}: runner pid {pid} is still alive and {noun} {pane} could not be verified gone; record "
                      f"kept (confirm/kill pid {pid} if it is the runner, or remove {self.store.record_path(name)})")
                return 1
        except ServiceError as error:
            if not already_idle:
                self.set_stopping(name, False, data.get("token"))
            print(f"{name}: {error}; record kept")
            return 1
        self.mark_stopped(name, data)  # this run's record only: a newer start's stays
        print(f"{name}: stopped{closed}")
        return 0

    # The pane-state hook (Herdr's laneguard plugin) -------------------------------------------------------

    def closed(self, pane: str, name: str | None = None, token: str | None = None) -> int:
        """A pane closed or exited (the provider's pane-state hook): each active record of that pane whose pane is
        gone (locate: an event may describe an earlier occupant of a reused ID, or a pane that moved) is recorded
        gone and told, unless a stop is under way or its exit was told already."""
        from mux_service import runner

        for each in [name] if name else self.store.names():
            data = self.store.read_record(each)
            if not data or data.get(self.pane_key) != pane or data.get("stopped_at") or data.get("gone_at"):
                continue
            if self.stopping(data) or (token is not None and data.get("token") != token):
                continue
            if self.where_now(each, data):  # still there (a stale event), or moved to new IDs
                continue
            with self.store.locked():
                current = self.store.read_record(each)
                if not current or current.get("token") != data.get("token") or current.get(self.pane_key) != pane \
                        or current.get("gone_at") or current.get("stopped_at") or self.stopping(current):
                    continue
                current["gone_at"] = time.time()
                self.store.write_record(each, current)
            # Closing an idle shell after an exit already reported is not news.
            told = current.get("exit") and (not current.get("respawn") or current.get("health") == "interrupted")
            if not told:
                runner.Notices(self, each).gone(current, pane, current["gone_at"])
        return 0

    # list ---------------------------------------------------------------------------------------------------

    def list_services(self) -> int:
        prog, via = self.prog, self.via_machine
        for name in self.store.names():
            data = self.store.read_record(name)
            if not data:
                continue
            try:
                state, _ = self.state_of(name, data)
            except ServiceError as error:
                state = f"unknown ({error})"
            if state.startswith(DETACHED):  # stop keeps the record while the runner lives: end it first
                hint = f"stop: kill {data.get('runner_pid')} (its runner), then {prog} stop {name}{via}"
            else:
                hint = f"stop: {prog} stop {name}{via}"
                if state == "stopped":
                    hint = f"restart: {prog} restart {name}{via}"
                elif not state.startswith(("running", "stopping", "down")):
                    hint = f"restart: {prog} restart {name}{via}; {hint}"
            print(f"{name}\t{state}\t{data.get(self.pane_key) or '-'}\t{shlex.join(data.get('command') or [])}"
                  f"\t{hint}")
        return 0

    # The CLI ------------------------------------------------------------------------------------------------

    def parser(self) -> argparse.ArgumentParser:
        entry, doc = self.entry, self.entry.doc
        top = argparse.ArgumentParser(prog=entry.prog, description=doc.split("\n\n")[0],
                                      epilog=doc.split("\n\n", 1)[1], formatter_class=argparse.RawDescriptionHelpFormatter)
        commands = top.add_subparsers(dest="action", required=True, metavar="{start,restart,stop,list}")
        metavar = self.provider.workspace_metavar
        begin = commands.add_parser("start")
        begin.add_argument("name")
        begin.add_argument("--cwd", required=True)
        begin.add_argument("--ready", help="regex that marks the service ready")
        begin.add_argument("--timeout-s", type=float, default=60)
        begin.add_argument("--respawn", type=float, metavar="SECONDS", help="run the command again this long after it exits")
        begin.add_argument("--workspace", "--session", dest="workspace", help=entry.start_workspace_help,
                           metavar=metavar)
        again = commands.add_parser("restart")
        again.add_argument("name")
        again.add_argument("--workspace", "--session", dest="workspace", help=entry.restart_workspace_help,
                           metavar=metavar)
        end = commands.add_parser("stop")
        end.add_argument("names", nargs="+")
        listing = commands.add_parser("list")
        for command in (begin, again, end, listing):
            command.add_argument("--machine", help=entry.machine_help)
        for command in (begin, again):
            # Hidden: the lane a caller on another machine runs this for (--machine forwards the caller's); a caller
            # in a lane is that lane, whatever these say.
            command.add_argument("--lane-guard", help=argparse.SUPPRESS)
            command.add_argument("--lane-allow", help=argparse.SUPPRESS)
        runner = commands.add_parser("run")  # hidden: the service's runner, in its pane
        runner.add_argument("name")
        runner.add_argument("--token", required=True)
        # Hidden: the hook a pane's state change runs (Herdr's laneguard plugin): the pane-state-hook capability.
        gone = commands.add_parser("closed")
        gone.add_argument("pane")
        gone.add_argument("--name")
        gone.add_argument("--token")
        if entry.legacy_hooks:
            # Hidden: the hooks a pane herdr-service started before the generic runner still types (runner.py).
            hook = commands.add_parser("exited")
            hook.add_argument("name")
            hook.add_argument("code", type=int)
            hook.add_argument("--respawn", action="store_true")
            hook.add_argument("--token", required=True)
            hook.add_argument("--proto", type=int, default=1)
            shell = commands.add_parser("shell")
            shell.add_argument("name")
            shell.add_argument("--token", required=True)
            shell.add_argument("--lane", required=True)
        return top

    def parse(self, argv: list[str]) -> tuple[argparse.ArgumentParser, argparse.Namespace, list[str]]:
        """(parser, args, extra): the options before `--`, the command after it (args.command). Unknown options
        are a usage error, except for an older pane's `exited` hook, which gets them as `extra`."""
        top = self.parser()
        split = argv.index("--") if "--" in argv else len(argv)
        args, extra = top.parse_known_args(argv[:split])
        if extra and args.action != "exited":
            top.error(f"unrecognized arguments: {' '.join(extra)}")
        args.command = argv[split + 1:]
        return top, args, extra

    def check_names(self, top: argparse.ArgumentParser, names: Iterable[str]) -> None:
        if any(not NAME.fullmatch(name) for name in names):
            top.error(f"the name must be lowercase kebab, at most 28 characters (the {self.provider.place} is "
                      f"svc-<name>)")

    @staticmethod
    def check_respawn(top: argparse.ArgumentParser, args: argparse.Namespace) -> None:
        if args.respawn is not None and args.respawn <= 0:
            top.error("--respawn takes a positive number of seconds")
