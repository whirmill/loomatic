"""mux-service's runner, inside the service's pane, the same on every provider (docs/mux.md, mux-service).

The provider opens the pane running `<entry> run <name> --token T -- <command>` (a Rex window's program; on Herdr the
tab's shell execs it, so the runner's PID is the pane's identity). The runner records its PID and pane, then runs the
command until it ends for good: a header before each run (start, run, cwd, command, restart policy, stop command) and
one line after each exit, all carrying the token; the --ready line watched on every run (only lines after the run's
marker count); with --respawn the command runs again (SECONDS after a run that lasted MUX_SERVICE_FAST_S, else
doubling up to MUX_SERVICE_BACKOFF_MAX_S); a Ctrl-C typed by hand stops it for good. When it ends the runner execs your
login shell (with a lane's markers for a lane's service), so the pane stays open with the output on screen; on a
deliberate stop it ends quietly; when its pane closes (SIGHUP) it records `gone_at` and tells.

How it tells the user is the program-status capability (Notices): where the provider shows a program's status (Rex)
the runner reports its state there (working, idle once up, error when down, done when back up, idle when interrupted,
cleared on stop) and adds an OSC 9 notice on a failure; elsewhere (Herdr) each transition is a notification (down,
back up, exited, interrupted, its pane closed).

The hooks of an older pane: herdr-service once typed `{ herdr-service run ... } always { herdr-service exited ...
--proto 2 }` into the pane's shell, and such a pane calls them back on each run and exit until it is restarted. They
stay as thin shims onto the same pieces: `run` of a record that keeps `pane_shell` (the older pane's identity) runs the
command once (legacy_run), `exited` records its exit and respawn delay (legacy_exited), `shell` execs the lane's login
shell.
"""
from __future__ import annotations

import argparse
import contextlib
import os
import re
import signal
import subprocess
import sys
import threading
import time
from pathlib import Path
from typing import TYPE_CHECKING, Any

import mux_provider
import mux_shared
from mux_shared import Capability
from mux_service.core import READY_LINES, Record, ServiceError, clock, exit_text, hhmmss, last_line, ready_after

if TYPE_CHECKING:
    from mux_service.core import ServiceCore

SOURCE = "loomatic:mux-service"  # who reports a service's status (Rex's program status app: mux-service)
# A command killed by SIGHUP most likely went with its pane: the same SIGHUP reaches the runner too, but a loaded
# machine may deliver the process group's signal to the command first, and the runner sees its exit before its own
# SIGHUP. It waits this long for that SIGHUP before calling it an exit.
HANGUP_GRACE_S = 1.0
LEGACY_PROTO = 2  # the newest protocol of an older pane's typed line (`exited ... --proto 2`)
OUT = threading.Lock()  # the runner's own lines and its status reports, one at a time


class Notices:
    """What the runner tells the user about one service, by the provider's program-status capability."""

    def __init__(self, core: ServiceCore, name: str) -> None:
        self.core, self.name = core, name
        self.provider = core.provider
        self.status = mux_provider.has(core.provider, Capability.PROGRAM_STATUS)

    def report(self, state: str, msg: str = "") -> None:
        """The service's program status (a root record on this terminal); only where the provider shows one."""
        if self.status:
            with OUT:
                self.provider.sidebar_status({}, "", SOURCE, state, msg)

    def alert(self, msg: str) -> None:
        """A failure beside the status report: a notice on this terminal (OSC 9 on Rex)."""
        with OUT:
            self.provider.notify(f"Service {self.name}", msg, here=True)

    def tell(self, title: str, body: str) -> None:
        """A notification, where the provider shows no program status; uncut (`whole`), as herdr-service sent them:
        its last words are the next step (a restart or stop hint)."""
        if not self.status:
            self.provider.notify(title, body, sound="request", whole=True)

    def hints(self, data: Record) -> tuple[str, str]:
        prog, via = self.core.prog, self.core.via(data)
        return f"{prog} stop {self.name}{via}", f"{prog} restart {self.name}{via}"

    def starting(self) -> None:
        self.report("working", f"{self.name} is starting")

    def up(self, was: str | None, data: Record) -> None:
        stop, _ = self.hints(data)
        since = data.get("down_at")
        if was == "down":
            if self.status:
                shown = f", down since {hhmmss(since)}" if isinstance(since, (int, float)) else ""
                self.report("done", f"{self.name} is back up at {hhmmss()}{shown}. Stop it: {stop}")
            else:
                shown = f", down since {clock(since)}" if isinstance(since, (int, float)) else ""
                self.tell(f"Service {self.name} is back up", f"Up again at {hhmmss()}{shown}. Stop it: {stop}")
        else:
            self.report("idle", f"{self.name} is up since {hhmmss()}. Stop it: {stop}")

    def exited(self, data: Record, code: int, now: float, *, interrupted: bool, again: bool, delay: float,
               said: str, pane: str | None) -> None:
        """A transition: up (or starting) to down."""
        stop, restart = self.hints(data)
        when = hhmmss(now)
        if self.status:
            said = f" Last output: {said.rstrip('.')}." if said else ""
            if interrupted:
                self.report("idle", f"{self.name} interrupted by hand at {when} (exit code {code}); not restarted."
                                    f"{said} Restart: {restart}")
            elif again:
                msg = (f"{self.name} is down: exit code {code} at {when} (exit {data['exits']}); restarting in "
                       f"{delay:g} s.{said} Stop it: {stop}")
                self.report("error", msg)
                self.alert(msg)
            else:
                msg = f"{self.name} exited with code {code} at {when}.{said} Restart: {restart}"
                self.report("done" if code == 0 else "error", msg)
                if code != 0:
                    self.alert(msg)
            return
        said = f" Last output: {said}" if said else ""
        if interrupted:
            self.tell(f"Service {self.name} interrupted by hand",
                      f"Ctrl-C at {when} (exit code {code}); not restarted.{said} Restart: {restart}")
        elif again:
            self.tell(f"Service {self.name} is down; restarting in {delay:g} s",
                      f"Exit code {code} at {when} (exit {data['exits']}).{said} It keeps respawning (backoff up to "
                      f"{self.core.backoff_cap(data):g} s) and tells once it is back up. Stop it: {stop}")
        else:
            self.tell(f"Service {self.name} exited",
                      f"Exit code {code} at {when}; {self.provider.pane_noun} {pane} is idle.{said} Restart: {restart}")

    def interrupted_waiting(self, data: Record) -> None:
        _, restart = self.hints(data)
        self.report("idle", f"{self.name} interrupted by hand while waiting to respawn; not restarted. "
                            f"Restart: {restart}")

    def gone(self, data: Record, pane: object, at: float) -> None:
        """Its pane closed while the service ran (closed by hand, or its shell ended)."""
        _, restart = self.hints(data)
        if self.status:
            msg = (f"{self.name} terminated unexpectedly ({self.provider.place} closed by hand at {hhmmss(at)}). "
                   f"Restart: {restart}")
            with contextlib.suppress(OSError):
                self.report("error", msg)
            self.alert(msg)
            return
        self.tell(f"Service {self.name}: its pane closed",
                  f"Pane {pane} closed while the service ran (closed by hand, or its shell ended). Restart: {restart}")

    def stopped(self) -> None:
        self.report("clear")


def watch_up(core: ServiceCore, name: str, token: str, output: Any, data: Record, marker: str | None,
             done: threading.Event) -> None:
    """Mark the service up: its --ready line on this run (after the marker), or, without one, FAST_S alive.
    `output(lines)`: the service's last output lines, wherever its pane is now."""
    try:
        pattern = re.compile(data["ready"]) if marker and data.get("ready") else None
    except re.error:
        pattern = None
    if not pattern or not marker:
        if not done.wait(core.knob("FAST_S")):
            mark_up(core, name, token)
        return
    deadline = time.monotonic() + float(data.get("timeout_s") or 60)
    poll = core.knob("POLL_S")
    seen = False
    while not done.wait(poll) and time.monotonic() < deadline:
        if not core.active_token(core.store.read_record(name), token):
            return
        text = output(READY_LINES)
        if not text:
            continue
        seen, ready = ready_after(text.splitlines(), marker, seen, pattern, token)
        if ready:
            mark_up(core, name, token)
            return


def mark_up(core: ServiceCore, name: str, token: str) -> None:
    """The service is up: told the first time (where the provider shows a status) and when it comes back after
    being down."""
    marked = core.mark_up(name, lambda data: core.active_token(data, token))
    if marked is not None:
        Notices(core, name).up(*marked)


def lane_shell(name: str, lane: Any, say: Any = None) -> int:
    """The pane's login shell once the command is over; for a service started from a lane, with the lane's markers
    (service_lane_env: LOOMATIC_LANE, LOOMATIC_LANE_SERVICE)."""
    if lane is not None:
        os.environ.update(mux_shared.service_lane_env(lane))  # the shell exec'd below inherits them
    shell = os.environ.get("SHELL") or "/bin/zsh"
    sys.stdout.flush()
    try:
        os.execv(shell, [f"-{Path(shell).name}"])  # a login shell, as a multiplexer opens its own terminals
    except OSError as error:
        (say or print)(f"cannot start your shell {shell}: {error}")
    return 127


class Runner:
    """Runs the command until it ends for good: respawns, watches readiness, reports its state."""

    def __init__(self, core: ServiceCore, name: str, token: str, command: list[str]) -> None:
        self.core, self.name, self.token, self.command = core, name, token, command
        self.store = core.store
        self.notices = Notices(core, name)
        self.ids = core.provider.own_ids()  # this pane (on Herdr with its shell's PID: this runner, exec'd)
        self.interrupts: list[float] = []
        self.hung_up = False
        self.child: subprocess.Popen[bytes] | None = None
        self.lane: Any = None  # the record's lane once a run read it: the shell after the command keeps its markers

    def say(self, text: str) -> None:
        with OUT:
            print(f"{self.core.prog} {self.name} ({self.token}): {text}", flush=True)

    def pane(self) -> str | None:
        """The service's pane as recorded (this runner's own when the record names none)."""
        data = self.store.read_record(self.name) or {}
        recorded = data.get(self.core.pane_key) or self.ids.get(self.core.pane_key)
        return str(recorded) if recorded else None

    def output(self, lines: int) -> str:
        """The service's last output lines (core.tail), from its pane where the provider finds it now (verified the
        service's: a Herdr pane ID is reused, and a pane herdr-layout moved has a new one); empty when it cannot."""
        try:
            found = self.core.where_now(self.name, self.store.read_record(self.name) or {})
        except ServiceError:
            return ""
        return self.core.tail(str(found[self.core.pane_key]), lines) if found else ""

    def forward(self, signum: int) -> None:
        child = self.child
        if child and child.poll() is None:
            with contextlib.suppress(OSError):
                child.send_signal(signum)

    def on_interrupt(self, *_: Any) -> None:
        # Ctrl-C reaches the command and the runner alike (one foreground process group): the command decides how
        # to end, the runner notes that it was asked to.
        self.interrupts.append(time.time())

    def on_hangup(self, signum: int, _frame: Any) -> None:
        self.hung_up = True
        self.forward(signum)

    def await_hangup(self) -> None:
        """The command died of SIGHUP: wait up to HANGUP_GRACE_S for the runner's own (its pane closed)."""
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
        started = mux_shared.pid_started(pid)
        if started:
            changes["runner_started"] = started
        changes.update({key: value for key, value in self.ids.items() if value})
        with self.store.locked():  # only a run still current: never a stopped or gone one that kept its token
            current = self.store.read_record(self.name)
            current_run = bool(current and current.get("token") == self.token and not current.get("stopped_at")
                               and not current.get("gone_at"))
            data = self.store.update(self.name, self.token, **changes) if current_run else None
        if data is None:
            self.say("no record of this run (a newer start replaced it, or it was stopped); not running it")
            return 1
        code = 0
        while True:
            run_start = time.time()
            data = self.store.update(self.name, self.token, run_started_at=run_start, next_run_at=None)
            if data is None or self.core.stopping(data):
                break
            code = self.run_once(data, run_start)
            if code == 128 + signal.SIGHUP:
                self.await_hangup()
            if self.hung_up:
                break
            again, delay, why = self.exited(code, self.interrupted_since(run_start) or code == 130)
            if not again:
                self.say(f"exited with {exit_text(code)}; not run again ({why})")
                break
            self.say(f"exited with {exit_text(code)}; runs again in {delay:g} s (Ctrl-C stops it for good)")
            if not self.pause(delay):
                if not self.hung_up:
                    data = self.store.read_record(self.name)
                    stopped = bool(data and self.core.stopping(data))
                    self.say("not run again (" + (f"stopped by {self.core.prog} stop" if stopped else
                                                  "interrupted while it waited to respawn") + ")")
                break
        return self.finish(code)

    def run_once(self, data: Record, run_start: float) -> int:
        stop, restart = self.notices.hints(data)
        for line in self.core.header(data, int(data.get("exits") or 0) + 1, run_start, stop, restart):
            self.say(line)
        health = data.get("health")
        done = threading.Event()
        if health == "starting":
            self.notices.starting()
        if health != "up":
            marker = None
            if data.get("ready"):
                marker = f"{self.token}.{int(data.get('exits') or 0) + 1}.{int(run_start * 1000)}"
                self.say(f"run {int(data.get('exits') or 0) + 1} ({marker})")
            threading.Thread(target=watch_up, args=(self.core, self.name, self.token, self.output, dict(data), marker,
                                                    done), daemon=True).start()
        if data.get("lane") is not None:  # started from a lane: the command runs with its markers
            self.lane = data["lane"]
            os.environ.update(mux_shared.service_lane_env(data["lane"]))  # the shell after it keeps them too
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
        """Record this exit and report a transition; whether to run it again, after how long, and why not. The last
        output is read before the exit is recorded, so a start waiting on the record gets the report right after."""
        now = time.time()
        before = self.store.read_record(self.name) or {}
        was = before.get("health") or "up"
        fast = now - float(before.get("run_started_at") or now) < self.core.knob("FAST_S")
        news = was not in ("down", "interrupted") or (was == "down" and not fast)
        said = last_line(self.output(40), self.token) if news else ""
        with self.store.locked():
            data = self.store.read_record(self.name)
            if data is None or data.get("token") != self.token or self.core.stopping(data):
                # stopped on purpose, or a record a newer start replaced: quiet
                stopped = bool(data and self.core.stopping(data))
                return False, 0.0, f"stopped by {self.core.prog} stop" if stopped else "no longer its record"
            outcome = self.core.record_exit(data, code, now, interrupted=interrupted, respawn=True)
            self.store.write_record(self.name, data)
        if outcome.was not in ("down", "interrupted"):  # a transition: up (or starting) to down
            pane = self.pane()
            self.notices.exited(data, code, now, interrupted=interrupted, again=outcome.again, delay=outcome.delay,
                                said=said, pane=pane)
        _, restart = self.notices.hints(data)
        why = "interrupted by hand" if interrupted else f"no --respawn; start it again: {restart}"
        return outcome.again, outcome.delay, why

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
        with self.store.locked():
            data = self.store.read_record(self.name)
            if data and data.get("token") == self.token:
                data.pop("next_run_at", None)
                quiet = self.core.stopping(data) or self.hung_up
                if not quiet:
                    data["health"] = "interrupted"
                self.store.write_record(self.name, data)
                if not quiet:
                    self.notices.interrupted_waiting(data)
        return False

    def finish(self, code: int) -> int:
        """Leave the pane: quiet on a stop, record gone_at (and tell, best effort) on a hangup, else exec the login
        shell."""
        gone_at: float | None = None
        notify_gone = False
        with self.store.locked():
            data = self.store.read_record(self.name)
            mine = bool(data and data.get("token") == self.token)
            was_stopping = bool(mine and data is not None and self.core.stopping(data))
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
                self.store.write_record(self.name, data)
        if self.hung_up:
            if notify_gone and gone_at is not None and data is not None:
                self.notices.gone(data, data.get(self.core.pane_key), gone_at)
            return code
        if was_stopping:
            # Flush `clear` before recording `stopped_at`, so `stop` does not close the pane ahead of it.
            self.notices.stopped()
            with self.store.locked():
                current = self.store.read_record(self.name)
                if current and current.get("token") == self.token:
                    current["stopped_at"] = time.time()
                    current.pop("runner_pid", None)
                    current.pop("runner_started", None)
                    self.store.write_record(self.name, current)
            return code
        lane = data.get("lane") if data and data.get("lane") is not None else self.lane
        return lane_shell(self.name, lane, self.say)


# The hooks of an older Herdr pane (its typed line) --------------------------------------------------------------

def legacy_run(core: ServiceCore, name: str, token: str, command: list[str]) -> int:
    """`run` typed by an older herdr-service before the command (its `always` block then runs `exited`): run it
    once, note a Ctrl-C (the exit hook reads it), watch for "up"; a closed pane (SIGHUP) is recorded and told."""
    store, notices = core.store, Notices(core, name)
    now = time.time()
    with store.locked():
        data = store.read_record(name)
        if not core.active_token(data, token):
            return 1
        assert data is not None
        data["run_started_at"] = now
        data.pop("interrupted_at", None)
        data.pop("next_run_at", None)
        store.write_record(name, data)
    stop, restart = notices.hints(data)
    for line in core.header(data, int(data.get("exits") or 0) + 1, now, stop, restart):
        print(f"{core.prog} {name} ({token}): {line}", flush=True)
    interrupts: list[float] = []
    # Ctrl-C reaches the command and this runner alike (one foreground process group); the command decides how
    # to end, and the runner records that it was asked to. A trapping command such as ssh exits 255, not 130.
    signal.signal(signal.SIGINT, lambda *_: interrupts.append(time.time()))
    done = threading.Event()
    # As the older pane's own runner did: its start watched the first run's --ready line itself; a run after the
    # service went down prints its marker, and only the lines after it count.
    if data.get("health") != "up" and not (data.get("health") == "starting" and data.get("ready")):
        marker = None
        if data.get("ready") and data.get("health") == "down":
            marker = f"{token}.{int(now)}"
            print(f"{core.prog}: {name} run {int(data.get('exits') or 0) + 1} ({marker})", flush=True)

        def output(lines: int) -> str:
            try:  # an older pane's runner reads only a pane that is verified the service's
                found = core.where_now(name, store.read_record(name) or {})
            except ServiceError:
                return ""
            return core.tail(str(found[core.pane_key]), lines) if found else ""

        threading.Thread(target=watch_up, args=(core, name, token, output, dict(data), marker, done),
                         daemon=True).start()
    held: list[subprocess.Popen[bytes]] = []
    hung_up = threading.Event()

    def on_hangup(signum: int, _frame: Any) -> None:
        # The pane closed (by hand, or its shell ended): the same SIGHUP reaches the command; tell it on.
        hung_up.set()
        for child in held:
            with contextlib.suppress(OSError):
                child.send_signal(signum)

    signal.signal(signal.SIGHUP, on_hangup)
    env = None
    if data.get("lane") is not None:  # started from a lane: the command runs with its markers
        env = {**os.environ, **mux_shared.service_lane_env(data["lane"])}
    try:
        child = subprocess.Popen(command, env=env)
    except OSError as error:
        done.set()
        print(f"{core.prog} {name}: cannot run {command[0]}: {error}", file=sys.stderr)
        return 127
    held.append(child)
    signal.signal(signal.SIGTERM, lambda signum, _: child.send_signal(signum))
    code = child.wait()
    done.set()
    if code == -signal.SIGHUP:  # a loaded machine may deliver the group's SIGHUP to the command first
        hung_up.wait(HANGUP_GRACE_S)
    if hung_up.is_set():
        gone: Record | None = None
        with store.locked():
            current = store.read_record(name)
            if core.active_token(current, token):
                assert current is not None
                current["gone_at"] = time.time()
                store.write_record(name, current)
                gone = current
        if gone is not None:  # told outside the lock, as Runner.finish does: the multiplexer may be slow
            notices.gone(gone, gone.get(core.pane_key), gone["gone_at"])
        return 128 + signal.SIGHUP
    if interrupts:
        with store.locked():
            current = store.read_record(name)
            if core.active_token(current, token):
                assert current is not None
                current["interrupted_at"] = interrupts[0]
                store.write_record(name, current)
    return 128 - code if code < 0 else code  # never re-raised: the always block and the hook decide


def legacy_exited(core: ServiceCore, name: str, code: int, respawn: bool, token: str, proto: int = 1) -> int:
    """`exited`, run by an older pane's shell after its command: record, tell on transitions; with --respawn, 0 runs
    it again. Protocol 2 (the `always` line) sleeps the respawn delay here; protocol 1 (older still) leaves it to the
    shell's `sleep` and is respawned at its fixed interval; another protocol is told and not respawned."""
    store, notices = core.store, Notices(core, name)
    now = time.time()

    def say(outcome: str) -> None:
        with contextlib.suppress(OSError):
            print(f"{core.prog} {name} ({token}): exited with {exit_text(code)}; {outcome}", flush=True)

    if proto not in (1, LEGACY_PROTO):
        say(f"not run again (its pane runs an unknown hook protocol {proto})")
        with store.locked():
            data = store.read_record(name)
            if not core.active_token(data, token):
                return 1
            assert data is not None
            data["exit"], data["health"] = {"code": code, "at": now}, "down"
            store.write_record(name, data)
        if core.active_token(store.read_record(name), token):
            _, restart = notices.hints(data)
            core.provider.notify(f"Service {name}: its pane runs an unknown hook protocol {proto}",
                                 f"Exit code {code}; not respawned. Restart it to retype its line: {restart}",
                                 whole=True)
        return 1
    with store.locked():
        data = store.read_record(name)
        if not core.active_token(data, token):
            say("not run again (stopped, or a newer start replaced this run)")
            return 1  # stopped on purpose, or a record a newer start replaced: quiet, and end any loop
        assert data is not None
        run_start = float(data.get("run_started_at") or now)
        at = data.get("interrupted_at")
        interrupted = code == 130 or (isinstance(at, (int, float)) and at >= run_start - 1)
        # Protocol 2 sleeps the backoff delay in the hook; protocol 1's shell respawns at the fixed interval.
        outcome = core.record_exit(data, code, now, interrupted=interrupted, respawn=respawn, backoff=proto >= 2)
        data.pop("gave_up", None)
        store.write_record(name, data)
    _, restart = notices.hints(data)
    if outcome.was not in ("down", "interrupted"):  # a transition: up (or starting) to down
        try:
            found = core.where_now(name, data)
        except ServiceError:
            found = None
        pane = str(found[core.pane_key]) if found else None
        said = last_line(core.tail(pane, 40), token) if pane else ""
        if not core.active_token(store.read_record(name), token):
            return 1
        notices.exited(data, code, now, interrupted=interrupted, again=outcome.again, delay=outcome.delay,
                       said=said, pane=data.get(core.pane_key))
    if outcome.again:
        say(f"runs again in {outcome.delay:g} s (Ctrl-C stops it for good)")
    else:
        say("not run again (" + ("interrupted by hand" if interrupted else
                                 f"no --respawn; start it again: {restart}") + ")")
        return 1
    if proto < 2:
        return 0 if core.active_token(store.read_record(name), token) else 1
    try:
        until = now + outcome.delay  # Ctrl-C here (a stop, or by hand) ends the loop
        while (left := until - time.time()) > 0:
            time.sleep(min(left, 1.0))
    except KeyboardInterrupt:
        with store.locked():
            data = store.read_record(name)
            active = core.active_token(data, token)
            if active and data is not None:
                data.pop("next_run_at", None)
                data["health"] = "interrupted"
                store.write_record(name, data)
        with contextlib.suppress(OSError):
            why = "interrupted while it waited to respawn" if active else "stopped"
            print(f"{core.prog} {name} ({token}): not run again ({why})", flush=True)
        return 1
    with store.locked():
        data = store.read_record(name)
        if not core.active_token(data, token):
            return 1
        assert data is not None
        data.pop("next_run_at", None)
        store.write_record(name, data)
    return 0


def legacy(data: Record | None) -> bool:
    """A record of a pane an older herdr-service started (its shell typed the hooks): it keeps `pane_shell`."""
    return bool(data and data.get("pane_shell"))


def hidden(core: ServiceCore, args: argparse.Namespace) -> int:
    """The pane's side of the command line: the runner (`run`) and an older pane's hooks (`exited`, `shell`)."""
    if args.action == "run":
        if core.entry.legacy_hooks and legacy(core.store.read_record(args.name)):
            return legacy_run(core, args.name, args.token, args.command)
        return Runner(core, args.name, args.token, args.command).run()
    if args.action == "exited":
        try:
            return legacy_exited(core, args.name, args.code, args.respawn, args.token, args.proto)
        except KeyboardInterrupt:
            return 130
    if args.action == "shell":
        return lane_shell(args.name, {"name": args.lane or mux_shared.UNNAMED_LANE})
    raise ServiceError(f"no {args.action} on {core.provider.name}")
