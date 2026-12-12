"""Rex backend of mux-service: a persistent service in its own owned Rex window (docs/mux.md, "Rex service").

  mux-service start <name> --cwd DIR [--ready REGEX] [--timeout-s N] [--respawn SECONDS] [--workspace SESSION] [--machine M] -- <command>...
  mux-service restart <name> [--workspace SESSION] [--machine M]
  mux-service stop  <name>... [--machine M]
  mux-service list [--machine M]

The same commands, options and records as herdr-service, on Rex (a session is Herdr's workspace, a
window its tab, a block its pane). `start` defaults to the dedicated `"services"` session (created
unfocused and unique under a session lock with the service's window as its first, so no idle shell
window is left behind; a windowless or closed-by-hand `"services"` session is reused via `window new`
or recreated cleanly; works outside a Rex terminal without REX_BLOCK/REX_SESSION; pass `--workspace` /
`--session` to target another session). It opens window `svc-<name>` without taking focus, runs the
service there and, with --ready, waits for a matching output line (default 60 s). It refuses a name
whose block is still open, and a window labeled svc-<name> it has no record of. A service that does not
get ready exits 1 with its last output and stays up for you to inspect or stop; one that exits during
the wait is reported at once.

The window runs this module's runner (`run`) through your interactive login shell: it runs the
command, watches for the --ready line on every run, and with --respawn SECONDS runs it again after
each exit: SECONDS after a run that lasted MUX_SERVICE_FAST_S (60), else doubling from SECONDS up to
MUX_SERVICE_BACKOFF_MAX_S (300); it never gives up. Before each run it prints a header (start, run, cwd, command,
restart policy, stop command) and after each exit one line (exit code or signal, whether it runs again), all
carrying its token. A Ctrl-C typed by hand stops it for good. When it
ends, the runner execs your login shell, so the window stays open with the output on screen.

From a delegated lane (mux_shared.lane_caller), `start` records the lane (`lane`: its name, or "(unnamed)") and
the runner runs the command, and the login shell it execs afterwards, with that lane's exec-time guard
(lane_authority.service_env: LOOMATIC_LANE, an empty LOOMATIC_LANE_ALLOW: no capability in a service window, the
shims first on PATH, the pre-push hook);
a lane whose guard cannot be set up here does not start (the runner, should it fail later, runs nothing: exit
126). `restart` keeps the recorded lane (a lane restarting it gives its own). docs/orchestration.md, exec-time guard.

Notices: the runner reports the service's state with the program status protocol (OSC 7501), and
Rex's own Program Activity shows it and notifies: working while it starts, idle once up, error when
it goes down (once per transition: the first exit after it was up), done when it is back up (its
--ready line matched again on a new run, or, without --ready, the run lasted MUX_SERVICE_FAST_S),
idle when interrupted by hand, and the record is cleared on `stop`. On unexpected exit while the
terminal is still alive (crash, non-zero exit, or a respawning service going down), the runner also
emits an OSC 9 terminal notification right beside OSC 7501 so notices reach the user directly. A
block closed by hand takes the runner's terminal with it (the SIGHUP handler records `gone_at` and
makes a best-effort write only); closed-by-hand services are surfaced by `mux-service list`.

`restart` stops the service if its block is still open or its runner is still alive, then starts it again
with the recorded cwd, command, --ready, --timeout-s and --respawn; it targets the `"services"` session
(moving legacy services that ran in a caller's session into `"services"`), unless the service was pinned
with `--workspace`/`--session` or an override is passed to `restart`. If an explicitly pinned session no
longer exists, `restart` fails before stopping the service; pass `--workspace` with a current session.
`--workspace services` (the default label) is the unpinned default on `start` and `restart`.
`stop` marks the service as stopping (so its exit is quiet), sends Ctrl-C, waits up to MUX_SERVICE_STOP_S
(15) for the runner to end, then closes the block and verifies it is gone; it never marks the record stopped
while the recorded runner (identity-checked by PID and start time) is still alive or the block is not verified
gone. It keeps a stopped record with the launch specification, so `restart` starts it again and repeating
`stop` is harmless (`already stopped`). It only touches services `start` recorded. `start`, `stop` and
`restart` of one name run one at a time (another one at the same time is refused); every action checks the
name. `list` checks each recorded block on its own: running,
exited (code, time, shell idle), stopping, stopped, `gone (closed by hand at ...)` when `gone_at` was
recorded, `running, detached` when Rex no longer finds the block but its recorded runner (identity-checked
by PID and start time) still runs (the block left its session; `stop` then keeps the record and names the
runner's PID), or `gone`. Explicit block calls strip REX_BLOCK and REX_SESSION so services in other sessions
(or moved to another session) still inspect, tail, list and stop cleanly.

With --machine <label> (a Rex host, `rex hosts`, through its first ssh:// endpoint) the whole command runs on
that host's mux-service over SSH (a login shell, so its own PATH, with MUX_BACKEND=rex): the window opens on the
host's Rex server, the records and the runner live there, --cwd is a path there, and its notices show on that
server. Every --machine is dropped from the forwarded command (no second hop); from a lane, `start` and
`restart` forward the lane as the hidden --lane-guard (its name only), which an older mux-service refuses. The
output and exit code are the remote command's; an unreachable host exits 255 with SSH's message.

Records: ${XDG_STATE_HOME:-~/.local/state}/mux-service/rex/<name>.json.
"""
from __future__ import annotations

import argparse
import base64
import contextlib
import os
import re
import secrets
import signal
import subprocess
import sys
import threading
import time
from pathlib import Path
from typing import Any

if __package__ in (None, ""):  # run as a file: the window's runner
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import mux_shared  # noqa: E402
from mux_rex import client  # noqa: E402
from mux_rex.client import NOT_FOUND, parse_lstart, pid_alive, pid_identity, pid_started  # noqa: E402,F401
from mux_service import core  # noqa: E402
from mux_service.core import DEFAULT_WORKSPACE as DEFAULT_SESSION_LABEL  # noqa: E402
from mux_service.core import Record, ServiceError, hhmmss  # noqa: E402

PROG = "mux-service"
APP = "mux-service"  # the program status `app` key
SELF = Path(__file__).resolve()
START_S = 30.0  # without --ready, how long `start` waits for the runner to begin
CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
LSTART_TOLERANCE_S = 2
# A command killed by SIGHUP most likely went with its window: the same SIGHUP reaches the runner too, but a loaded
# machine may deliver the process group's signal to the command first, and the runner sees its exit before its own
# SIGHUP. It waits this long for that SIGHUP before calling it an exit.
HANGUP_GRACE_S = 1.0
DETACHED = "running, detached"
osc9 = mux_shared.osc9  # every OSC 9 notification is mux_shared's


class Rex(core.Backend):
    name = "rex"
    prog = PROG
    state_parts = ("mux-service", "rex")
    place = "window"
    workspace_noun = "session"
    workspace_hint = "a current session ID or label"
    workspace_metavar = "SESSION"
    start_workspace_help = "the Rex session to open the window in (default: services)"
    restart_workspace_help = "start it in this Rex session instead of the default/recorded one"
    machine_help = "a Rex host (rex hosts): run this command there"
    lane_actions = ("start", "restart")
    knob_prefixes = ("MUX_SERVICE_", "HERDR_SERVICE_")
    doc = __doc__ or ""

    def find_workspace(self, target: str) -> tuple[str | None, str | None]:
        return find_session(target)

    def state_of(self, name: str, data: Record) -> tuple[str, bool]:
        return state_of(name, data)

    def handle_text(self, data: Record) -> str:
        return str(data.get("block_id") or "-")

    def via(self) -> str:
        return VIA

    def list_hint(self, name: str, data: Record, state: str) -> str | None:
        if state.startswith(DETACHED):  # stop keeps the record while the runner lives: end it first
            return f"stop: kill {data.get('runner_pid')} (its runner), then {PROG} stop {name}{VIA}"
        return None


# Set by `--machine` on the caller's side, so hints printed on the host name it.
MACHINE = os.environ.get("MUX_SERVICE_MACHINE") or None
VIA = f" --machine {MACHINE}" if MACHINE else ""
CORE = core.ServiceCore(Rex())
REX = client.Client(("MUX_SERVICE_REX",), "rex not found: install Rex, or set MUX_SERVICE_REX to its CLI",
                    ServiceError)

# The records and their locks (mux_service.core.Store): one store, so the locks' re-entrancy is shared.
record_dir = CORE.store.record_dir
record_path = CORE.store.record_path
read_record = CORE.store.read_record
write_record = CORE.store.write_record
update = CORE.store.update
locked = CORE.store.locked
session_locked = CORE.store.lock(".session.lock")  # session lookup/creation and service starts
operation = CORE.store.operation  # start/stop/restart of one name
knob = CORE.knob
stopping = CORE.stopping
respawn_delay = CORE.respawn_delay


# Rex ----------------------------------------------------------------------------------------

rex_bin = REX.binary
rex = REX.run
rex_json = REX.json
block_window = REX.block_window


def list_sessions() -> list[Record]:
    """All Rex sessions (`rex ls --json --short=false`). Works outside a Rex terminal."""
    raw = rex_json("ls", "--json", "--short=false").get("sessions") or []
    return [row for row in raw if isinstance(row, dict)]


def find_session(target: str) -> tuple[str | None, str | None]:
    """Match `target` by session_id first, then label; returns (session_id, label) or (None, None)."""
    return core.match_workspace(list_sessions(), target, "session_id")


def labeled_window(session: str, name: str) -> str | None:
    """A window labeled svc-<name> in the session (None when the session has no windows)."""
    try:
        windows = rex_json("window", "ls", "-s", session, "--json", "--short=false").get("windows") or []
    except ServiceError as error:
        if "no windows" in str(error).lower():
            return None
        raise
    return next((str(row.get("window_id")) for row in windows if row.get("label") == f"svc-{name}"), None)


def tail(block: str | None, lines: int = 15) -> str:
    """The block's last non-blank output lines; empty when it cannot be read."""
    if not block:
        return ""
    try:
        text = rex("capture", "-b", block, "--trim", "--unwrap")  # a wrapped runner line keeps its token
    except ServiceError:
        return ""
    return "\n".join([line.rstrip() for line in text.splitlines() if line.strip()][-lines:])


def _record_timestamp(data: Record) -> float | None:
    """Numeric `run_started_at` or `started_at` from a record, else None."""
    for key in ("run_started_at", "started_at"):
        value = data.get(key)
        if core.number(value):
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
    alive, current = pid_identity(pid)
    if not alive:
        return False
    recorded = data.get("runner_started")
    cur_ts = parse_lstart(current)
    if recorded and current:
        rec_ts = parse_lstart(recorded)
        if cur_ts is not None and rec_ts is not None:
            return abs(cur_ts - rec_ts) <= LSTART_TOLERANCE_S
        return current == recorded
    if not recorded and cur_ts is not None:
        record_ts = _record_timestamp(data)
        if record_ts is not None and cur_ts > record_ts + LSTART_TOLERANCE_S:
            return False
    return True


def busy(block: str, data: Record) -> bool:
    """True while the runner (and so the service, or its respawn wait) holds the block.

    Checks the record first (`shell_pid`, `stopped_at`, `gone_at`, or a dead recorded `runner_pid`
    means it is not busy without calling Rex); otherwise Rex's process call says whether anything runs."""
    if data.get("shell_pid") or data.get("stopped_at") or data.get("gone_at"):
        return False
    runner = data.get("runner_pid")
    if runner and not runner_alive(data):
        return False
    try:
        info = rex_json("block", "call", "-b", block, "process")
    except ServiceError as error:
        if error.status == NOT_FOUND:
            return False
        raise
    return bool(info.get("foreground"))


def state_of(name: str, data: Record) -> tuple[str, bool]:
    """This record's state from its own block, and whether the block is open."""
    block = data.get("block_id")
    window = block_window(block)
    if not window:
        if data.get("stopped_at"):
            return "stopped", False
        gone = core.gone_state(data)
        if gone != "gone":
            return gone, False
        if runner_alive(data):  # the block left its session (detached), not closed: the service still runs
            return (f"{DETACHED} (Rex no longer finds block {block}; runner pid {data.get('runner_pid')} still "
                    "runs)"), False
        return "gone", False
    assert block
    if busy(block, data):
        if stopping(data):
            return "stopping", True
        return core.busy_state(data, starting_note=True), True
    return core.idle_state(data), True


# Commands -----------------------------------------------------------------------------------

def runner_argv(name: str, token: str, command: list[str]) -> list[str]:
    return [sys.executable, "-B", str(SELF), "run", name, "--token", token, "--", *command]


def window_env() -> list[str]:
    """--env flags for the window: where the records are, which rex, and the tuning knobs that are set."""
    flags = ["--env", f"MUX_SERVICE_REX={rex_bin()}"]
    if os.environ.get("XDG_STATE_HOME"):
        flags += ["--env", f"XDG_STATE_HOME={os.environ['XDG_STATE_HOME']}"]
    for name in CORE.knobs_set():
        flags += ["--env", f"MUX_SERVICE_{name}={knob(name):g}"]
    return flags


def _session_missing_error(error: ServiceError) -> bool:
    text = str(error).lower()
    return error.status == NOT_FOUND and "session" in text and "not found" in text


def _create_service_session(session_label: str, label: str, cwd: Path, name: str, token: str,
                            command: list[str]) -> tuple[str, str, str]:
    made = rex_json("new", session_label, "--window", label, "-c", str(cwd), "--interactive", "--json",
                    *window_env(), "--", *runner_argv(name, token, command))
    session = str(made.get("session_id") or "")
    first = (made.get("initial_windows") or [{}])[0]
    window = str(first.get("window_id") or "")
    block = str((first.get("block_ids") or [""])[0])
    if not session or not block:
        raise ServiceError("rex new returned no session or block")
    return session, window, block


def _create_service_window(session: str, label: str, cwd: Path, name: str, token: str,
                           command: list[str]) -> tuple[str, str]:
    created = rex_json("window", "new", label, "-s", session, "-c", str(cwd), "--focus=false", "--interactive",
                       "--json", *window_env(), "--", *runner_argv(name, token, command))
    block = str((created.get("block_ids") or [""])[0])
    if not block:
        raise ServiceError("rex window new returned no block")
    return str(created.get("window_id") or ""), block


def start_lane(args: argparse.Namespace) -> dict[str, str] | None:
    """The lane this start runs its command for (ServiceCore.start_lane): the caller's, else the one given (a
    restart's recorded lane, or --lane-guard); its exec-time guard must be usable here, or no start."""
    given = getattr(args, "lane", None)
    if given is None:
        given = core.given_lane(args)  # --lane-allow, from an older caller, is never trusted
    return CORE.start_lane(args.name, given)


def via(data: Record) -> str:
    """What hints append for a service started with --machine (on the host, naming it)."""
    return f" --machine {data['machine']}" if data.get("machine") else ""


def start(args: argparse.Namespace) -> int:
    with operation(args.name):
        return launch(args)


def launch(args: argparse.Namespace) -> int:
    """Start the service (under its operation lock: `start`, or `restart` after its stop)."""
    name = args.name
    lane = start_lane(args)
    if args.ready:
        try:
            re.compile(args.ready)
        except re.error as error:
            raise ServiceError(f"--ready {args.ready!r} is not a valid regex: {error}") from None
    cwd = Path(args.cwd).expanduser().resolve()
    if not cwd.is_dir():
        # Rex starts a window whose directory does not exist in your home directory, without an error.
        raise ServiceError(f"--cwd {cwd} is not a directory")
    explicit = None if args.workspace == DEFAULT_SESSION_LABEL else args.workspace  # "services": the unpinned default
    token = secrets.token_hex(4)
    label = f"svc-{name}"
    with session_locked():
        old = read_record(name)
        if old:
            state, open_ = state_of(name, old)
            if open_ or runner_alive(old):
                detail = state if open_ else f"runner pid {old.get('runner_pid')} still alive"
                raise ServiceError(f"{name} already has block {old.get('block_id')} ({detail}); restart it: {PROG} "
                                   f"restart {name}{VIA}, or stop it: {PROG} stop {name}{VIA}")
        # The previous gone/stopped record (and its restart spec) stays until the new one replaces it below,
        # and is put back if the window cannot be opened.
        if explicit:
            session, session_label = find_session(explicit)
            if session is None:
                session, session_label = explicit, None
            create_session = False
        else:
            session, _ = find_session(DEFAULT_SESSION_LABEL)
            session_label = DEFAULT_SESSION_LABEL
            create_session = session is None
        if not create_session:
            assert session is not None
            try:
                stray = labeled_window(session, name)
            except ServiceError as error:
                if not explicit and _session_missing_error(error):
                    session, create_session, stray = None, True, None
                else:
                    raise
            if stray:
                raise ServiceError(f"window {stray} is labeled svc-{name} but {PROG} has no record of it (left over or "
                                   f"started by hand); read it (rex capture -w {stray} -s {session}) and close it yourself, "
                                   f"then start again")
        now = time.time()
        data: Record = {"backend": "rex", "block_id": None, "window_id": None, "session_id": session,
                        "session_label": session_label, "cwd": str(cwd), "command": args.command,
                        "ready": args.ready, "timeout_s": args.timeout_s, "respawn": args.respawn,
                        "token": token, "started_at": now, "run_started_at": now, "health": "starting"}
        if explicit:
            data["workspace_override"] = True
        if lane is not None:
            data["lane"] = lane  # the runner runs the command with the lane's exec-time guard
        if MACHINE:
            data["machine"] = MACHINE  # started through --machine: its hints name the host
        with locked():
            write_record(name, data)
        try:
            if create_session:
                session, window, block = _create_service_session(DEFAULT_SESSION_LABEL, label, cwd, name, token, args.command)
            else:
                assert session is not None
                try:
                    window, block = _create_service_window(session, label, cwd, name, token, args.command)
                except ServiceError as error:
                    if not explicit and _session_missing_error(error):
                        session, window, block = _create_service_session(DEFAULT_SESSION_LABEL, label, cwd, name, token,
                                                                         args.command)
                    else:
                        raise
        except ServiceError:
            with locked():
                current = read_record(name)
                if current and current.get("token") == token:
                    if old:
                        write_record(name, old)
                    else:
                        record_path(name).unlink(missing_ok=True)
            raise
        update(name, token, block_id=block, window_id=window, session_id=session, session_label=session_label)
    where = f"{name}: session {session}, window {window}, block {block}; stop with: {PROG} stop {name}{VIA}"
    wait_started(name, token, block, args, where)
    respawn = f"; respawns {args.respawn:g} s after each exit" if args.respawn else ""
    print(f"started {where}{respawn}")
    return 0


def wait_started(name: str, token: str, block: str, args: argparse.Namespace, where: str) -> None:
    """With --ready, until the runner marks it up; without, until the runner begins. Exits and a closed
    window end the wait at once."""
    limit = args.timeout_s if args.ready else min(args.timeout_s, START_S)
    deadline = time.monotonic() + limit
    next_check = 0.0
    while True:
        data = read_record(name)
        if not data or data.get("token") != token:
            raise ServiceError(f"{name}: its record was replaced or removed while it started")
        if args.ready and data.get("health") == "up":
            return
        if not args.ready and data.get("runner_pid"):
            return
        if data.get("exits"):
            code = (data.get("exit") or {}).get("code")
            raise ServiceError(f"{name} exited before it was ready (exit code {code}). {where}\n{tail(block)}")
        now = time.monotonic()
        if now >= next_check:
            if not block_window(block):
                raise ServiceError(f"{name}: its window closed before it was ready. {where}")
            next_check = now + 1.0
        if now >= deadline:
            if not args.ready:
                raise ServiceError(f"{name}: its runner did not begin within {limit:g} s. {where}\n{tail(block)}")
            state = "it is still running" if block_window(block) and busy(block, data) else "it is not running"
            raise ServiceError(f"{name} not ready after {limit:g} s; {state}. {where}\n{tail(block)}")
        time.sleep(0.1)


def set_stopping(name: str, on: bool) -> Record | None:
    with locked():
        data = read_record(name)
        if data is None:
            return None
        if on:
            data["stopping_at"] = time.time()
        else:
            data.pop("stopping_at", None)
        write_record(name, data)
        return data


def wait_until_idle(name: str, block: str) -> bool:
    """True once the runner ended (record-first: `stopped_at`/`gone_at`/`shell_pid` or a dead recorded
    `runner_pid`, zero Rex calls; falling back to a 1 s Rex probe only when no `runner_pid` was ever
    recorded) within MUX_SERVICE_STOP_S."""
    deadline = time.monotonic() + knob("STOP_S")
    next_probe = 0.0
    while True:
        data = read_record(name) or {}
        if data.get("stopped_at") or data.get("gone_at") or data.get("shell_pid"):
            return True
        if not runner_alive(data):
            if data.get("runner_pid"):
                return True
            now = time.monotonic()
            if now >= next_probe:
                if not block_window(block) or not busy(block, data):
                    return True
                next_probe = now + 1.0
        left = deadline - time.monotonic()
        if left <= 0:
            return False
        time.sleep(min(0.1, left))


# What a stopped record keeps: the launch specification `restart` starts again, and the run's token.
LAUNCH_SPEC = ("backend", "cwd", "command", "ready", "timeout_s", "respawn", "session_id", "session_label",
               "workspace_override", "lane", "machine", "token")


def stopped_record(data: Record) -> Record:
    return {**{key: data[key] for key in LAUNCH_SPEC if key in data}, "stopped_at": time.time()}


def mark_stopped(name: str, data: Record) -> None:
    """Keep the stopped record (its launch specification) of this run, unless a newer start replaced it."""
    with locked():
        current = read_record(name)
        if current is None or current.get("token") == data.get("token"):
            write_record(name, stopped_record(current or data))


def stop(names: list[str]) -> int:
    failed = 0
    for name in names:
        try:
            with operation(name):
                failed |= stop_one(name)
        except ServiceError as error:
            print(error)
            failed = 1
    return failed


def stop_one(name: str) -> int:
    """Stop one service (under its operation lock); 0 when it is stopped, 1 when not (said on stdout)."""
    # Read the record first before polling Rex or sending Ctrl-C.
    data = read_record(name)
    if data is None:
        print(f"{name}: not started by {PROG}")
        return 1
    block = data.get("block_id")
    alive = runner_alive(data)
    if data.get("stopped_at") and not block and not alive:
        print(f"{name}: already stopped")
        return 0
    if data.get("gone_at") and not alive:
        mark_stopped(name, data)
        print(f"{name}: stopped, block {block} closed")
        return 0
    already_idle = (
        bool(data.get("shell_pid"))
        or (bool(data.get("stopped_at")) and not alive)
        or (bool(data.get("runner_pid")) and not alive)
    )
    if not already_idle:
        # Marked first, so the runner stays quiet about this deliberate stop.
        data = set_stopping(name, True)
        if data is None:
            print(f"{name}: not started by {PROG}")
            return 1
        block = data.get("block_id")
    try:
        if block and block_window(block):
            if not already_idle:
                rex("send-key", "-b", block, "ctrl+c")
                if not wait_until_idle(name, block):
                    set_stopping(name, False)
                    print(f"{name}: still running in {block} after Ctrl-C; inspect it (rex capture -b {block})")
                    return 1
            with contextlib.suppress(ServiceError):
                rex("block", "close", block)
            if block_window(block):
                if not already_idle:
                    set_stopping(name, False)
                print(f"{name}: block {block} is still open")
                return 1
        latest = read_record(name) or data
        if runner_alive(latest):
            if not already_idle:
                set_stopping(name, False)
            pid = latest.get("runner_pid")
            print(f"{name}: runner pid {pid} is still alive and block {block} could not "
                  f"be verified gone; record kept (confirm/kill pid {pid} if it is the runner, "
                  f"or remove {record_path(name)})")
            return 1
    except ServiceError as error:
        if not already_idle:
            set_stopping(name, False)
        print(f"{name}: {error}; record kept")
        return 1
    mark_stopped(name, read_record(name) or data)
    print(f"{name}: stopped, block {block} closed")
    return 0


def restart(name: str, workspace: str | None, given: dict[str, str] | None = None) -> int:
    with operation(name):
        data = read_record(name)
        if data is None:
            raise ServiceError(f"{name} was not started by {PROG}; start it with {PROG} start")
        found = CORE.restart_target(name, workspace, data.get("session_id"), bool(data.get("workspace_override")))
        target = found[0] if found else None
        if (block_window(data.get("block_id")) or runner_alive(data)) and stop_one(name):
            raise ServiceError(f"{name} did not stop, so it was not restarted")
        # The caller's lane (start_lane), else the one a caller elsewhere forwarded, else the recorded one: a
        # service a lane started keeps its guard when restarted.
        args = argparse.Namespace(name=name, cwd=data["cwd"], ready=data.get("ready"),
                                  timeout_s=data.get("timeout_s") or 60, respawn=data.get("respawn"),
                                  workspace=target, command=data["command"], lane=given or data.get("lane"))
        return launch(args)


def list_services() -> int:
    return CORE.list_services()


# The runner, inside the service's window ----------------------------------------------------

_OUT = threading.Lock()


def program_status(state: str, msg: str = "", app: str = APP) -> str:
    """An OSC 7501 report for the root record (base64 msg, one line, within the protocol's limits)."""
    pairs = [f"state={state}"]
    if state != "clear":
        pairs.append(f"app={app}")
        text = CONTROL.sub(" ", msg).strip()
        if text:
            if len(text) > 400:
                text = text[:397] + "..."
            pairs.append("msg=" + base64.b64encode(text.encode()).decode())
    return f"\x1b]7501;{':'.join(pairs)}\x1b\\"


def report(state: str, msg: str = "") -> None:
    with _OUT:
        sys.stdout.write(program_status(state, msg))
        sys.stdout.flush()


def notify_terminal(msg: str) -> None:
    with _OUT, contextlib.suppress(OSError):
        sys.stdout.write(osc9(msg))
        sys.stdout.flush()


def last_output(block: str | None, token: str) -> str:
    """The service's last output line, preferring one that is not a debug line, without the runner's lines
    (they carry the token)."""
    return core.last_line(tail(block, 40), token)


def mark_up(name: str, token: str) -> None:
    """The service is up: idle the first time, done when it comes back after being down."""
    marked = CORE.mark_up(name, lambda data: data.get("token") == token and not stopping(data))
    if marked is None:
        return
    was, data = marked
    if was == "down":
        since = data.get("down_at")
        since = f", down since {hhmmss(since)}" if isinstance(since, (int, float)) else ""
        report("done", f"{name} is back up at {hhmmss()}{since}. Stop it: {PROG} stop {name}{via(data)}")
    else:
        report("idle", f"{name} is up since {hhmmss()}. Stop it: {PROG} stop {name}{via(data)}")


def watch_up(name: str, token: str, block: str | None, data: Record, marker: str | None,
             done: threading.Event) -> None:
    """Mark the service up: its --ready line on this run (after the marker), or, without one, FAST_S alive."""
    try:
        pattern = re.compile(data["ready"]) if marker and data.get("ready") else None
    except re.error:
        pattern = None
    if not pattern or not marker:
        if not done.wait(knob("FAST_S")):
            mark_up(name, token)
        return
    deadline = time.monotonic() + float(data.get("timeout_s") or 60)
    poll = knob("POLL_S")
    seen = False
    while not done.wait(poll) and time.monotonic() < deadline:
        text = tail(block, 100000)
        if not text:
            continue
        seen, ready = core.ready_after(text.splitlines(), marker, seen, pattern, token)
        if ready:
            mark_up(name, token)
            return


class Runner:
    """Runs the command until it ends for good: respawns, watches readiness, reports its state."""

    def __init__(self, name: str, token: str, command: list[str]) -> None:
        self.name, self.token, self.command = name, token, command
        self.block = os.environ.get("REX_BLOCK") or None
        self.interrupts: list[float] = []
        self.hung_up = False
        self.child: subprocess.Popen[bytes] | None = None
        self.lane: Any = None  # the record's lane once a run read it: the shell after the command keeps its guard

    def say(self, text: str) -> None:
        with _OUT:
            print(f"{PROG} {self.name} ({self.token}): {text}", flush=True)

    def forward(self, signum: int) -> None:
        child = self.child
        if child and child.poll() is None:
            with contextlib.suppress(OSError):
                child.send_signal(signum)

    def on_interrupt(self, *_: Any) -> None:
        # Ctrl-C reaches the command and the runner alike (one foreground process group): the command
        # decides how to end, the runner notes that it was asked to.
        self.interrupts.append(time.time())

    def on_hangup(self, signum: int, _frame: Any) -> None:
        self.hung_up = True
        self.forward(signum)

    def await_hangup(self) -> None:
        """The command died of SIGHUP: wait up to HANGUP_GRACE_S for the runner's own (its window closed)."""
        deadline = time.monotonic() + HANGUP_GRACE_S
        while not self.hung_up and time.monotonic() < deadline:
            time.sleep(0.01)

    def interrupted_since(self, at: float) -> bool:
        return any(when >= at - 1 for when in self.interrupts)

    def run(self) -> int:
        signal.signal(signal.SIGINT, self.on_interrupt)
        signal.signal(signal.SIGTERM, lambda signum, _: self.forward(signum))
        signal.signal(signal.SIGHUP, self.on_hangup)
        pid = os.getpid()
        changes: dict[str, Any] = {"runner_pid": pid, "shell_pid": None}
        started = pid_started(pid)
        if started:
            changes["runner_started"] = started
        if self.block:
            changes["block_id"] = self.block
        data = update(self.name, self.token, **changes)
        if data is None:
            self.say("no record of this run (a newer start replaced it, or it was stopped); not running it")
            return 1
        self.block = self.block or data.get("block_id")
        code = 0
        while True:
            run_start = time.time()
            data = update(self.name, self.token, run_started_at=run_start, next_run_at=None)
            if data is None or stopping(data):
                break
            code = self.run_once(data, run_start)
            if code == 128 + signal.SIGHUP:
                self.await_hangup()
            if self.hung_up:
                break
            again, delay, why = self.exited(code, self.interrupted_since(run_start) or code == 130)
            if not again:
                self.say(f"exited with {core.exit_text(code)}; not run again ({why})")
                break
            self.say(f"exited with {core.exit_text(code)}; runs again in {delay:g} s (Ctrl-C stops it for good)")
            if not self.pause(delay):
                if not self.hung_up:
                    data = read_record(self.name)
                    self.say("not run again (" + (f"stopped by {PROG} stop" if data and stopping(data) else
                                                  "interrupted while it waited to respawn") + ")")
                break
        return self.finish(code)

    def run_once(self, data: Record, run_start: float) -> int:
        for line in CORE.header(data, int(data.get("exits") or 0) + 1, run_start, f"{PROG} stop {self.name}{via(data)}",
                                f"{PROG} restart {self.name}{via(data)}"):
            self.say(line)
        health = data.get("health")
        done = threading.Event()
        if health == "starting":
            report("working", f"{self.name} is starting")
        if health != "up":
            marker = None
            if data.get("ready"):
                marker = f"{self.token}.{int(data.get('exits') or 0) + 1}.{int(run_start * 1000)}"
                self.say(f"run {int(data.get('exits') or 0) + 1} ({marker})")
            threading.Thread(target=watch_up, args=(self.name, self.token, self.block, dict(data), marker, done),
                             daemon=True).start()
        if data.get("lane") is not None:  # started from a lane: the command runs with its exec-time guard
            self.lane = data["lane"]
            try:
                os.environ.update(mux_shared.service_guard_env(data["lane"]))  # the shell after it keeps it too
            except RuntimeError as error:
                done.set()
                self.say(f"not running the command: it was started from a lane, but {error}")
                return 126
        try:
            self.child = subprocess.Popen(self.command)
        except OSError as error:
            done.set()
            self.say(f"cannot run {self.command[0]}: {error}")
            return 127
        code = self.child.wait()
        done.set()
        self.child = None
        return 128 - code if code < 0 else code

    def exited(self, code: int, interrupted: bool) -> tuple[bool, float, str]:
        """Record this exit and report a transition; whether to run it again, after how long, and why not."""
        now = time.time()
        with locked():
            data = read_record(self.name)
            if data is None or data.get("token") != self.token or stopping(data):
                # stopped on purpose, or a record a newer start replaced: quiet
                return False, 0.0, f"stopped by {PROG} stop" if data and stopping(data) else "no longer its record"
            outcome = CORE.record_exit(data, code, now, interrupted=interrupted, respawn=True)
            write_record(self.name, data)
        was, again, delay = outcome.was, outcome.again, outcome.delay
        if was not in ("down", "interrupted"):  # a transition: up (or starting) to down
            said = last_output(self.block, self.token)
            said = f" Last output: {said.rstrip('.')}." if said else ""
            when = hhmmss(now)
            if interrupted:
                report("idle", f"{self.name} interrupted by hand at {when} (exit code {code}); not restarted."
                               f"{said} Restart: {PROG} restart {self.name}{via(data)}")
            elif again:
                msg = (f"{self.name} is down: exit code {code} at {when} (exit {data['exits']}); "
                       f"restarting in {delay:g} s.{said} Stop it: {PROG} stop {self.name}{via(data)}")
                report("error", msg)
                notify_terminal(msg)
            else:
                msg = f"{self.name} exited with code {code} at {when}.{said} Restart: {PROG} restart {self.name}{via(data)}"
                report("done" if code == 0 else "error", msg)
                if code != 0:
                    notify_terminal(msg)
        why = "interrupted by hand" if interrupted else f"no --respawn; start it again: {PROG} restart {self.name}{via(data)}"
        return again, delay, why

    def pause(self, delay: float) -> bool:
        """Sleep the respawn delay; False when a Ctrl-C (by hand or a stop) or a hangup ends the loop."""
        began = time.time()
        until = began + delay
        while (left := until - time.time()) > 0:
            if self.hung_up or self.interrupted_since(began + 1):
                break
            time.sleep(min(left, 0.2))
        else:
            return True
        with locked():
            data = read_record(self.name)
            if data and data.get("token") == self.token:
                data.pop("next_run_at", None)
                quiet = stopping(data) or self.hung_up
                if not quiet:
                    data["health"] = "interrupted"
                write_record(self.name, data)
                if not quiet:
                    report("idle", f"{self.name} interrupted by hand while waiting to respawn; not restarted. "
                                   f"Restart: {PROG} restart {self.name}{via(data)}")
        return False

    def finish(self, code: int) -> int:
        """Leave the window: quiet on a stop, record gone_at (with best-effort SIGHUP write) on hangup, else exec the login shell."""
        gone_at: float | None = None
        notify_gone = False
        with locked():
            data = read_record(self.name)
            mine = bool(data and data.get("token") == self.token)
            was_stopping = bool(mine and data is not None and stopping(data))
            if mine and data is not None and not was_stopping:
                data.pop("runner_pid", None)
                data.pop("runner_started", None)
                if self.hung_up:
                    gone_at = time.time()
                    data["gone_at"] = gone_at
                    told = bool(data.get("exit") and (not data.get("respawn") or data.get("health") == "interrupted"))
                    notify_gone = not told
                else:
                    data["shell_pid"] = os.getpid()  # the shell exec'd below keeps this pid
                write_record(self.name, data)
        if self.hung_up:
            if notify_gone and gone_at is not None:
                msg = (f"{self.name} terminated unexpectedly (window closed by hand at {hhmmss(gone_at)}). "
                       f"Restart: {PROG} restart {self.name}{via(data or {})}")
                with contextlib.suppress(OSError):
                    report("error", msg)
                notify_terminal(msg)
            return code
        if was_stopping:
            # Flush `clear` before recording `stopped_at`, so `stop` does not close the block ahead of it.
            report("clear")
            with locked():
                current = read_record(self.name)
                if current and current.get("token") == self.token:
                    current["stopped_at"] = time.time()
                    current.pop("runner_pid", None)
                    current.pop("runner_started", None)
                    write_record(self.name, current)
            return code
        return self.guarded_shell(code, data.get("lane") if data and data.get("lane") is not None else self.lane)

    def guarded_shell(self, code: int, lane: Any) -> int:
        """The window's login shell once the command is over; for a service started from a lane, with the lane's
        exec-time guard (service_guard_env: LOOMATIC_LANE, no capability, the shims first on PATH, the pre-push
        hook), as herdr-service's guarded_shell. A guard that cannot be set up opens no shell: 126 (fail closed,
        system review carbon-b F6)."""
        if lane is not None:
            try:
                os.environ.update(mux_shared.service_guard_env(lane))  # the shell exec'd below inherits it
            except RuntimeError as error:
                self.say(f"no shell here: it ran for a lane, but {error}")
                return 126
        shell = os.environ.get("SHELL") or "/bin/zsh"
        sys.stdout.flush()
        try:
            os.execv(shell, [f"-{Path(shell).name}"])  # a login shell, as Rex opens its own terminals
        except OSError as error:
            self.say(f"cannot start your shell {shell}: {error}")
        return code


# Entry point --------------------------------------------------------------------------------

def parser() -> argparse.ArgumentParser:
    return CORE.parser()


def rex_host(label: str) -> dict[str, str]:
    """A Rex host of `rex hosts` and the SSH target of its first ssh:// endpoint; adding one is the user's."""
    found, target = client.find_host(rex_json("hosts", "--json").get("hosts"), label)
    if found is None:
        raise ServiceError(f"no Rex host {label!r} (rex hosts); adding one is the user's: rex hosts add {label} "
                           f"ssh://USER@HOST")
    if not target:
        endpoints = ", ".join(item for item in found.get("endpoints") or [] if isinstance(item, str)) or "none"
        raise ServiceError(f"the Rex host {found.get('label')} has no usable ssh:// endpoint ({endpoints}): "
                           f"{PROG} --machine runs over SSH")
    return {"label": str(found.get("label") or label), "target": target}


def on_machine(label: str, argv: list[str]) -> int:
    """Run this mux-service command on a Rex host's mux-service over SSH (see the module help)."""
    host = rex_host(label)
    remote = ["env", "MUX_BACKEND=rex", f"MUX_SERVICE_MACHINE={host['label']}", PROG,
              *core.remote_args(argv, mux_shared.lane_caller())]
    # No timeout: the remote command is the user's (a start's --ready wait, a stop's grace period), on an SSH
    # connection of its own.
    try:
        return subprocess.run(mux_shared.ssh_argv(host["target"], remote, held=True)).returncode
    except OSError as error:
        raise ServiceError(f"ssh to {label} failed: {error}") from None


def main(argv: list[str]) -> int:
    top, args, _ = CORE.parse(argv)
    CORE.check_names(top, getattr(args, "names", None) or ([args.name] if getattr(args, "name", None) else []))
    if args.action in ("start", "run") and not args.command:
        top.error("give the command after --")
    if args.action == "start":
        CORE.check_respawn(top, args)
    try:
        if getattr(args, "machine", None):
            return on_machine(args.machine, argv)
        if args.action == "start":
            return start(args)
        if args.action == "restart":
            return restart(args.name, args.workspace, core.given_lane(args))
        if args.action == "stop":
            return stop(args.names)
        if args.action == "run":
            return Runner(args.name, args.token, args.command).run()
        return list_services()
    except ServiceError as error:
        print(f"{PROG} {args.action}: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
