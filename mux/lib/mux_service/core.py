"""mux-service's backend-neutral core: the command lifecycle, records and locks, the state texts, exits and respawn
backoff, readiness scanning, the lane a service runs for, the CLI parser and the `list` output (docs/mux.md,
mux-service).

A backend (mux_rex/service.py on Rex, herdr/bin/herdr-service on Herdr) is a thin adapter, a Backend subclass: it
says where a service runs (a Rex window, a Herdr tab), how one is opened, checked and closed there, and how its
runner or exit hook tells the user. Everything else is here, the same on both:

- the lifecycle (ServiceCore.main): parsing and the name, command and --respawn checks; --machine (the whole
  command run on that machine's own mux-service over SSH: on_machine, with the backend's `machine` route); start
  (the backend's `start`, after check_launch on --ready and --cwd), restart (under the name's operation lock, the
  record read, then the backend's `relaunch`), stop (each name under its operation lock, the backend's `stop_one`,
  a failure said and the next name stopped), list, the hidden runner (`run`) and the backend's own hidden hooks;
  every ServiceError (and the backend's `errors`) printed as `<prog> <action>: <message>`, exit 1;
- capabilities (docs/mux.md, Capability differences; mux_shared.CAPABILITIES): `closed`, the hook a pane's state
  change runs (Herdr's laneguard plugin), needs the pane-state-hook capability: on a backend without it, it exits
  69 naming the gap (mux_shared.require_capability), never emulated;
- the record directory (${XDG_STATE_HOME:-~/.local/state}/<backend's path>/<name>.json, replaced atomically,
  read-modify-writes under one re-entrant `.lock`), the tuning knobs (STOP_S, FAST_S, BACKOFF_MAX_S, POLL_S under
  the backend's prefixes), the exit bookkeeping (fast exits, the doubling respawn delay, health transitions), the
  `list` line, the restart's target workspace and the subcommands' options.

Each backend builds one ServiceCore(<its Backend>()) and keeps it, never a module global that changes.
"""
from __future__ import annotations

import argparse
import contextlib
import fcntl
import json
import os
import re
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

import mux_shared
from mux_shared import Capability

DEFAULT_WORKSPACE = "services"  # the dedicated workspace (Herdr) or session (Rex) services open in
NAME = re.compile(r"[a-z][a-z0-9-]{0,27}")
KNOBS = {"STOP_S": 15.0, "FAST_S": 60.0, "BACKOFF_MAX_S": 300.0, "POLL_S": 1.0}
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
        state = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state")
        return state.joinpath(*self.parts)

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
    if number(gone_at):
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
    start and restart, so the remote runs the command with that lane's exec-time guard there (an older remote,
    which does not know the option, refuses to start it). Its name only: no capability there."""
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
    sends, is never trusted: a service window holds no capability."""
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


# The backend ---------------------------------------------------------------------------------

class Backend:
    """Where a service runs. Subclasses set the attributes and implement the methods."""

    name = ""  # rex | herdr
    prog = ""  # the command users type: mux-service | herdr-service
    state_parts: tuple[str, ...] = ()  # the record directory under XDG_STATE_HOME
    place = "window"  # what a service runs in, in messages: window (Rex) or tab (Herdr)
    workspace_noun = "session"  # what --workspace names: session (Rex) or workspace (Herdr)
    workspace_hint = "a current session ID or label"
    workspace_metavar: str | None = "SESSION"
    start_workspace_help = ""
    restart_workspace_help = ""
    machine_help = ""
    lane_actions: tuple[str, ...] = ("start",)  # the subcommands that take the hidden --lane-guard
    knob_prefixes: tuple[str, ...] = ("MUX_SERVICE_",)  # the first set wins
    doc = ""
    lenient: tuple[str, ...] = ()  # hidden subcommands that take options they do not know (a newer caller's)
    errors: tuple[type[Exception], ...] = (ServiceError,)  # what main() says as `<prog> <action>: ...`, exit 1

    @property
    def capabilities(self) -> frozenset[Capability]:
        """This backend's capabilities (mux_shared.CAPABILITIES, docs/mux.md's table)."""
        return mux_shared.backend_capabilities(self.name)

    def dumps(self, data: Record) -> str:
        return pretty_json(data)

    def find_workspace(self, target: str) -> tuple[str | None, str | None]:
        """(ID, label) of the session or workspace `target` names, or (None, None)."""
        raise NotImplementedError

    def state_of(self, name: str, data: Record) -> tuple[str, bool]:
        """The record's state, and whether its pane or window is open."""
        raise NotImplementedError

    def handle_text(self, data: Record) -> str:
        """The `list` column naming the service's pane (Herdr) or block (Rex)."""
        raise NotImplementedError

    def via(self) -> str:
        """What hints append to name where this runs (Herdr: ` --machine M` on a caller's behalf)."""
        return ""

    def list_hint(self, name: str, data: Record, state: str) -> str | None:
        """A backend's own `list` hint for this state, else None (the common ones)."""
        return None

    def add_hidden(self, commands: Any) -> None:
        """The backend's own hidden subcommands beyond `run` and `closed`."""

    # The lifecycle, driven by ServiceCore ------------------------------------------------------

    def parsed(self, args: argparse.Namespace, extra: list[str]) -> None:
        """After parsing: `extra` holds a lenient subcommand's unknown options."""

    def machine(self, label: str) -> tuple[str, list[str]]:
        """--machine LABEL: (its SSH target, the variables the remote command runs with, `NAME=value`)."""
        raise NotImplementedError

    def start(self, args: argparse.Namespace) -> int:
        """Start a service: the record, then its window or tab; its runner's readiness. Exit status."""
        raise NotImplementedError

    def relaunch(self, name: str, data: Record, workspace: str | None, given: dict | None) -> int:
        """Restart a recorded service (`data`), under its operation lock: stop it when it runs, start it again where
        restart_target says, for the caller's lane, else `given`, else the recorded one. Exit status."""
        raise NotImplementedError

    def stop_one(self, name: str) -> int:
        """Stop one service, under its operation lock: 0 when stopped, 1 when not (said on stdout); ServiceError
        when it cannot be."""
        raise NotImplementedError

    def run(self, args: argparse.Namespace) -> int:
        """The hidden runner, inside the service's window or tab: runs args.command (args.name, args.token)."""
        raise NotImplementedError

    def hidden(self, args: argparse.Namespace) -> int:
        """One of the backend's own hidden subcommands (add_hidden), or `closed` on a backend with its capability."""
        raise ServiceError(f"no {args.action} on {self.name}")


# The core ------------------------------------------------------------------------------------

class ServiceCore:
    """What both backends do the same way, around their Backend."""

    def __init__(self, backend: Backend) -> None:
        self.backend = backend
        self.store = Store(backend.state_parts, backend.dumps)

    # Knobs: MUX_SERVICE_* then HERDR_SERVICE_* on Rex, HERDR_SERVICE_* on Herdr ------------------

    def knob(self, name: str) -> float:
        for prefix in self.backend.knob_prefixes:
            value = os.environ.get(prefix + name)
            if value:
                try:
                    return float(value)
                except ValueError:
                    raise ServiceError(f"{prefix}{name}={value!r} is not a number") from None
        return KNOBS[name]

    def knobs_set(self) -> list[str]:
        """The knobs set in this environment, under any of the backend's prefixes."""
        return [name for name in KNOBS if any(os.environ.get(prefix + name) for prefix in self.backend.knob_prefixes)]

    # Records ------------------------------------------------------------------------------------

    def stopping(self, data: Record) -> bool:
        """A `stop` marked this service within its grace period (a stop that died leaves a stale mark)."""
        at = data.get("stopping_at")
        return isinstance(at, (int, float)) and time.time() - at < self.knob("STOP_S") + 30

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

    # The runner's own lines in the service's window (they carry its token, so readiness and "last output" skip
    # them) ---------------------------------------------------------------------------------------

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

    # The lifecycle --------------------------------------------------------------------------------

    def main(self, argv: list[str]) -> int:
        """The command line of `mux-service` (`herdr-service`) on this backend: the exit status."""
        backend = self.backend
        top, args, extra = self.parse(argv, lenient=backend.lenient)
        backend.parsed(args, extra)
        self.check_names(top, getattr(args, "names", None) or ([args.name] if getattr(args, "name", None) else []))
        if args.action in ("start", "run") and not args.command:
            top.error("give the command after --")
        if args.action == "start":
            self.check_respawn(top, args)
        try:
            if getattr(args, "machine", None):
                return self.on_machine(args.machine, argv)
            if args.action == "start":
                return backend.start(args)
            if args.action == "restart":
                return self.restart(args.name, args.workspace, given_lane(args))
            if args.action == "stop":
                return self.stop(args.names)
            if args.action == "run":
                return backend.run(args)
            if args.action == "list":
                return self.list_services()
            if args.action == "closed":
                mux_shared.require_capability(backend.name, Capability.PANE_STATE_HOOK, f"{backend.prog} closed",
                                              prog=backend.prog)
            return backend.hidden(args)
        except backend.errors as error:
            print(f"{backend.prog} {args.action}: {error}", file=sys.stderr)
            return 1

    def on_machine(self, label: str, argv: list[str]) -> int:
        """Run this command on machine `label`'s own mux-service over SSH (the backend's `machine` route): every
        --machine dropped (no second hop) and, from a lane, --lane-guard with its name (remote_args)."""
        target, env = self.backend.machine(label)
        remote = ["env", *env, self.backend.prog, *remote_args(argv, mux_shared.lane_caller())]
        # No timeout: the remote command is the user's (a start's --ready wait, a stop's grace period), so a held
        # stream on an SSH connection of its own, one call per command anyway.
        argv = mux_shared.ssh_argv(target, remote, held=True)
        try:
            code = subprocess.run(argv).returncode
        except OSError as error:
            raise ServiceError(f"ssh to {label} failed: {error}") from None
        if mux_shared.zsh_missing(argv, code):
            raise ServiceError(mux_shared.zsh_missing_message(label, target))
        return code

    def restart(self, name: str, workspace: str | None, given: dict | None = None) -> int:
        """Restart a recorded service under its operation lock (the backend's `relaunch`)."""
        prog = self.backend.prog
        with self.store.operation(name):
            data = self.store.read_record(name)
            if data is None:
                raise ServiceError(f"{name} was not started by {prog}; start it with {prog} start")
            return self.backend.relaunch(name, data, workspace, given)

    def stop(self, names: list[str]) -> int:
        """Stop each service under its operation lock; one that cannot be is said on stdout and the rest go on.
        0 when every one is stopped, else 1."""
        failed = 0
        for name in names:
            try:
                with self.store.operation(name):
                    failed |= self.backend.stop_one(name)
            except ServiceError as error:
                print(error)
                failed = 1
        return failed

    # Starting -----------------------------------------------------------------------------------

    @staticmethod
    def check_launch(ready: str | None, cwd: str) -> Path:
        """A start's --ready (a valid regex) and --cwd (a directory, which a backend may otherwise open in the home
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

    def start_lane(self, name: str, given: dict | None) -> dict | None:
        """The lane this start runs its command for (mux_shared.service_lane): the caller's, else `given` (a
        restart's recorded lane, or --lane-guard from a caller on another machine); its exec-time guard must be
        usable here, or no start."""
        try:
            return mux_shared.service_lane(given)
        except RuntimeError as error:
            raise ServiceError(f"{name} is started from a lane, but {error}; so it does not start") from None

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
        found, label = self.backend.find_workspace(target) if target else (None, None)
        if not found:
            raise ServiceError(f"{name}: {self.backend.workspace_noun} {target!r} no longer exists; "
                               f"pass --workspace with {self.backend.workspace_hint}")
        return found, label

    # list ---------------------------------------------------------------------------------------

    def list_services(self) -> int:
        prog, via = self.backend.prog, self.backend.via()
        for name in self.store.names():
            data = self.store.read_record(name)
            if not data:
                continue
            try:
                state, _ = self.backend.state_of(name, data)
            except ServiceError as error:
                state = f"unknown ({error})"
            hint = self.backend.list_hint(name, data, state)
            if hint is None:
                hint = f"stop: {prog} stop {name}{via}"
                if state == "stopped":
                    hint = f"restart: {prog} restart {name}{via}"
                elif not state.startswith(("running", "stopping", "down")):
                    hint = f"restart: {prog} restart {name}{via}; {hint}"
            print(f"{name}\t{state}\t{self.backend.handle_text(data)}\t{shlex.join(data.get('command') or [])}"
                  f"\t{hint}")
        return 0

    # The CLI ------------------------------------------------------------------------------------

    def parser(self) -> argparse.ArgumentParser:
        backend = self.backend
        doc = backend.doc
        top = argparse.ArgumentParser(prog=backend.prog, description=doc.split("\n\n")[0],
                                      epilog=doc.split("\n\n", 1)[1], formatter_class=argparse.RawDescriptionHelpFormatter)
        commands = top.add_subparsers(dest="action", required=True, metavar="{start,restart,stop,list}")
        workspace = {"metavar": backend.workspace_metavar} if backend.workspace_metavar else {}
        begin = commands.add_parser("start")
        begin.add_argument("name")
        begin.add_argument("--cwd", required=True)
        begin.add_argument("--ready", help="regex that marks the service ready")
        begin.add_argument("--timeout-s", type=float, default=60)
        begin.add_argument("--respawn", type=float, metavar="SECONDS", help="run the command again this long after it exits")
        begin.add_argument("--workspace", "--session", dest="workspace", help=backend.start_workspace_help, **workspace)
        again = commands.add_parser("restart")
        again.add_argument("name")
        again.add_argument("--workspace", "--session", dest="workspace", help=backend.restart_workspace_help,
                           **workspace)
        end = commands.add_parser("stop")
        end.add_argument("names", nargs="+")
        listing = commands.add_parser("list")
        for command in (begin, again, end, listing):
            command.add_argument("--machine", help=backend.machine_help)
        for action, command in (("start", begin), ("restart", again)):
            if action in backend.lane_actions:
                # Hidden: the lane a caller on another machine runs this for (herdr-service --machine forwards
                # the caller's); a caller in a lane is that lane, whatever these say.
                command.add_argument("--lane-guard", help=argparse.SUPPRESS)
                command.add_argument("--lane-allow", help=argparse.SUPPRESS)
        runner = commands.add_parser("run")  # hidden: the service's runner, typed or started in its pane
        runner.add_argument("name")
        runner.add_argument("--token", required=True)
        # Hidden: the hook a pane's state change runs (Herdr's laneguard plugin): the pane-state-hook capability.
        gone = commands.add_parser("closed")
        gone.add_argument("pane")
        gone.add_argument("--name")
        gone.add_argument("--token")
        backend.add_hidden(commands)
        return top

    def parse(self, argv: list[str], lenient: Iterable[str] = ()
              ) -> tuple[argparse.ArgumentParser, argparse.Namespace, list[str]]:
        """(parser, args, extra): the options before `--`, the command after it (args.command). Unknown options
        are a usage error except for the `lenient` subcommands, which get them as `extra`."""
        top = self.parser()
        split = argv.index("--") if "--" in argv else len(argv)
        args, extra = top.parse_known_args(argv[:split])
        if extra and args.action not in lenient:
            top.error(f"unrecognized arguments: {' '.join(extra)}")
        args.command = argv[split + 1:]
        return top, args, extra

    def check_names(self, top: argparse.ArgumentParser, names: Iterable[str]) -> None:
        if any(not NAME.fullmatch(name) for name in names):
            top.error(f"the name must be lowercase kebab, at most 28 characters (the {self.backend.place} is "
                      f"svc-<name>)")

    @staticmethod
    def check_respawn(top: argparse.ArgumentParser, args: argparse.Namespace) -> None:
        if args.respawn is not None and args.respawn <= 0:
            top.error("--respawn takes a positive number of seconds")
