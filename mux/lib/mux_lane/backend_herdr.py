"""The Herdr backend: bounded calls to the Herdr CLI and what they say about panes and agents.

The code here is what api.py and the call sites ran before the backend seam, moved unchanged:
the same herdr commands, bounds and error codes.
"""
from __future__ import annotations

import contextlib
import json
import os
import re
import shlex
import subprocess
import sys
import time
from collections.abc import Iterator
from contextvars import ContextVar
from pathlib import Path
from typing import cast

import herdr_shared
import mux_shared

from . import ctx
from .backend import Event, pick_workspace
from .config import CALL_S, LANE_NAME, START_READY_S, SUBMIT_MS
from .ctx import CURRENT, stopped_with
from .errors import LaneError
from .events import EVENTS, EventsUnavailable
from .state import lane_record, log, state_dir, state_path

# The lane marker and its allow list: a new tab's shell gets the first when it is created, the lane's export sets
# both.
LANE_MARK_KEYS = ("LOOMATIC_LANE", "LOOMATIC_LANE_ALLOW")

_PINNED_ROUTE: ContextVar[tuple[str, str | None] | None] = ContextVar("pinned_herdr_route", default=None)
EXITS = ("pane_exited", "pane_closed", "pane_moved")


def herdr_session(value: object) -> str:
    """Validate an explicit Herdr session (never interpret bad metadata as default)."""
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9._-]+", value) or value in (".", ".."):
        raise LaneError("missing or invalid Herdr session route")
    return value


@contextlib.contextmanager
def pinned_herdr(session: str, *, target: str | None = None) -> Iterator[None]:
    """For start/close or a peer liveness check: select the same explicit session on every call."""
    token = _PINNED_ROUTE.set((herdr_session(session), target))
    try:
        yield
    finally:
        _PINNED_ROUTE.reset(token)


@contextlib.contextmanager
def mirror_route(mirror: dict | None) -> Iterator[None]:
    """On a lane's machine, the calls inside on the Herdr session its mirror record names (start pinned it
    there): over SSH a plain `herdr` call and the default socket reach the default session instead. `mirror`
    is a .mirror record only (a coordinator's start record of a remote lane names the same session, for
    `herdr --machine`); a Rex mirror, the default session and an already pinned route are left as they are.
    LaneError for an invalid recorded session."""
    session = mirror.get("session") if mirror and mirror.get("backend") != "rex" else None
    if session is None or session == "default" or _PINNED_ROUTE.get() is not None:
        yield
        return
    with pinned_herdr(session):
        yield


_SESSION_SOCKETS: dict[str, Path | None] = {}


def events_socket() -> Path | None:
    """The socket of the Herdr event bus the current calls belong to: the pinned session's on this machine
    (`herdr session list`), else the one this process runs in (HERDR_SOCKET_PATH, else the default)."""
    route = _PINNED_ROUTE.get()
    if route is None or route[1] is not None or EVENTS is None:
        return EVENTS.socket_path() if EVENTS is not None else None
    session = route[0]
    if session not in _SESSION_SOCKETS:
        from .guard_route import herdr_route  # the same lookup a mirror's guard route uses
        found = herdr_route(session)
        _SESSION_SOCKETS[session] = Path(found["server"]) if found else None
    return _SESSION_SOCKETS[session]


def herdr_argv(args: tuple[str, ...], local: bool = False) -> list[str]:
    """Use a pinned route when requested; otherwise keep ordinary --machine routing.

    Over SSH, a herdr path the lane machine's preflight reported (ctx.MACHINE["herdr_path"], same target) runs
    without a login shell: the Herdr CLI needs neither its PATH nor secrets.zsh."""
    if not local and (route := _PINNED_ROUTE.get()):
        session, target = route
        command = ["herdr", "--session", session, *args]
        if not target:
            return command
        known = ctx.MACHINE.get("herdr_path") if ctx.MACHINE and ctx.MACHINE.get("target") == target else None
        if isinstance(known, str) and known.startswith("/"):
            return herdr_shared.ssh_argv(target, [known, *command[1:]], login=False)
        return herdr_shared.ssh_argv(target, command)
    return ["herdr", *(["--machine", ctx.MACHINE["label"]] if ctx.MACHINE and not local else []), *args]


def call_bound(args: tuple[str, ...]) -> float:
    """How long a herdr call may take: its own --timeout (ms) plus CALL_S."""
    with contextlib.suppress(ValueError, IndexError):
        return int(args[list(args).index("--timeout") + 1]) / 1000 + CALL_S
    return CALL_S


def herdr(*args: str) -> tuple[str | None, str | None]:
    """One herdr call: (agent state, None) or (None, error code); herdr_unresponsive past its bound."""
    try:
        with subprocess.Popen(herdr_argv(args), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                              stdin=subprocess.DEVNULL) as call:
            CURRENT.append(call)
            try:
                stdout, stderr = call.communicate(timeout=call_bound(args))
            except subprocess.TimeoutExpired:
                call.kill()
                call.wait()  # not communicate(): a child of it may still hold the pipes
                return None, "herdr_unresponsive"
            finally:
                CURRENT.remove(call)
    except OSError as error:
        return None, str(error)
    stopped_with(call)
    try:
        payload = json.loads(stdout or stderr)
    except json.JSONDecodeError:
        payload = {}
    state = (payload.get("result") or {}).get("agent", {}).get("agent_status")
    if state:
        return state, None
    return None, (payload.get("error") or {}).get("code") or f"exit {call.returncode}"


def herdr_json(*args: str, local: bool = False, timeout: float | None = None) -> dict:
    """A herdr call's `result`, or LaneError with its error code (`local`: this machine's server; `timeout`: a
    tighter bound than call_bound's). Run as `herdr` and Rex's rex_run run theirs: no stdin (a remote op's stdin
    is its coordinator's SSH session), in CURRENT and through stopped_with (a call a wait's replacement stopped ends that wait replaced, not exit -15)."""
    try:
        with subprocess.Popen(herdr_argv(args, local), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                              stdin=subprocess.DEVNULL) as call:
            CURRENT.append(call)
            try:
                stdout, stderr = call.communicate(timeout=timeout or call_bound(args))
            except subprocess.TimeoutExpired:
                call.kill()
                call.wait()  # not communicate(): a child of it may still hold the pipes
                raise LaneError(f"herdr {' '.join(args[:2])} failed (herdr_unresponsive)") from None
            finally:
                CURRENT.remove(call)
    except OSError as error:
        raise LaneError(f"herdr {args[0]} {args[1]}: {error}") from None
    stopped_with(call)
    try:
        payload = json.loads(stdout or stderr)
    except json.JSONDecodeError:
        payload = {}
    if call.returncode == 0 and isinstance(payload.get("result"), dict):
        return payload["result"]
    error = (payload.get("error") or {}).get("code") or f"exit {call.returncode}"
    raise LaneError(f"herdr {' '.join(args[:2])} failed ({error})")


GUARD_SETUP_FAILED = ("lane: exec-time guard setup failed here (lane-env failed or printed nothing), harness not "
                      "started (fail closed): rerun python3 scripts/bootstrap.py install --yes "
                      "--skip-dependency-install from the Loomatic checkout on this machine, then start the lane again")
# A peer that reported no guard (preflight `guard`): its mux component is missing or predates the report.
GUARD_UNREPORTED = ("{label}: its preflight reported no lane authority guard (no verified interpreter and "
                    "lane_authority.py there), so a lane cannot start with its exec-time guard (fail closed): sync that "
                    "machine (python3 scripts/bootstrap.py install --yes --skip-dependency-install from its Loomatic "
                    "checkout, mux component), then start the lane again")
# A peer that reported its guard without lane_env_checked (remote_ops.guard_paths): its `lane-env` predates the
# complete check (lane_exec_setup) and exports the shims directory even when a shim (git) is missing there.
GUARD_OUTDATED = ("{label}: its lane authority guard predates the complete exec-time guard check (its preflight "
                  "reported no lane_env_checked: its lane-env could start a lane with a shim missing), so a lane "
                  "cannot start there (fail closed): sync that machine (python3 scripts/bootstrap.py install --yes "
                  "--skip-dependency-install from its Loomatic checkout, mux component), then start the lane again")
# Every line lane-env prints: `export NAME=VALUE`, NAME one it sets (lane_auth.exec_env lane_exec_env) and VALUE as
# shlex.quote writes it (a word of its safe characters, or single-quoted pieces joined by "'"). Anything else is
# never eval'd.
LANE_ENV_EXPORT = ("^export (PATH|LOOMATIC_LANE_[A-Z0-9_]+|GIT_CONFIG_[A-Z0-9_]+)="
                   "([A-Za-z0-9_@%+=:,./-]+|('[^']*'|\"'\")+)$")


def lane_env_line(name: str | None = None) -> str:
    """The line that sets up a lane pane's exec-time guard: the lane's shims first on PATH and its
    pre-push hook, computed by the guard on the lane's machine from that shell's own environment
    (lane_authority.py lane-env).

    Fail closed (principle 6): when lane-env fails (its guard missing, incomplete or erroring), prints nothing (a
    guard that predates it), prints any line but an export of its own (LANE_ENV_EXPORT, checked before the eval), or
    leaves the lane's shims unset after it, the line prints GUARD_SETUP_FAILED (on stderr and in the lane's log) and
    exits the pane's shell, so `herdr agent start` finds no shell to start the harness in and the start fails
    (start_agent names the cause): no harness runs in a lane without its exec-time guard, as on Rex.

    A lane on another machine runs the guard its preflight reported there (the peer's own interpreter and
    lane_authority.py, as a Rex host's runner path); a peer that reported none, or one whose `lane-env` predates the
    complete check (no lane_env_checked), is refused before anything starts (starting.start, guard_refusal), and
    this line refuses it too rather than run a python3 found on PATH there or an older `lane-env`.
    With the lane's `name`, the guard's errors go to the lane's log on its machine (Rex's runner logs "exec-time
    guard not set up" there), else nowhere."""
    machine = ctx.MACHINE if isinstance(ctx.MACHINE, dict) else None
    guard = (machine or {}).get("guard") if machine else None

    def refused(errors: str) -> str:
        refusal = shlex.quote(GUARD_SETUP_FAILED)
        return (f"{{ _le={refusal}; printf '%s\\n' \"$_le\" >&2; printf '%s\\n' \"$_le\" >>{errors} 2>/dev/null; "
                "exit 1; }")

    def checked(run: str, errors: str) -> str:
        exports = f"{{ printf '%s\\n' \"$_le\" | LC_ALL=C grep -vqE {shlex.quote(LANE_ENV_EXPORT)}; [ $? -eq 1 ]; }}"
        return (f'_le=$({run}) && [ -n "$_le" ] && {exports} && eval "$_le" && [ -d "${{LOOMATIC_LANE_SHIMS:-}}" ] || '
                f"{refused(errors)}; unset _le")
    if ctx.MACHINE and not valid_guard(guard):
        return refused("/dev/null")  # never a python3 on the peer's PATH or an older lane-env (starting.start first)
    if guard is not None:
        python, script, logs = guard["python"], guard["path"], guard.get("log_dir")
    else:
        python, script = sys.executable, str(Path(__file__).resolve().parents[1] / "lane_authority.py")
        logs = str(state_dir())
    errors = (shlex.quote(str(Path(logs) / f"{name}.log")) if name and LANE_NAME.fullmatch(name)
              and isinstance(logs, str) and logs.startswith("/") else "/dev/null")
    return checked(f"{shlex.quote(python)} -B {shlex.quote(script)} lane-env </dev/null 2>>{errors}", errors)


def reported_guard(guard: object) -> bool:
    """A peer reported a guard (remote preflight's `guard`): absolute paths of its interpreter and its guard."""
    return (isinstance(guard, dict) and all(isinstance(guard.get(key), str) and guard[key].startswith("/")
                                            for key in ("python", "path")))


def valid_guard(guard: object) -> bool:
    """A peer's reported guard a lane may start with: reported (reported_guard) by a copy whose `lane-env` refuses a
    guard it cannot set up completely (lane_env_checked, remote_ops.guard_paths)."""
    return reported_guard(guard) and isinstance(guard, dict) and guard.get("lane_env_checked") is True


def guard_refusal(guard: object, label: str) -> str | None:
    """Why a lane cannot start on peer `label` with its reported guard (fail closed), None when it can."""
    if valid_guard(guard):
        return None
    return (GUARD_OUTDATED if reported_guard(guard) else GUARD_UNREPORTED).format(label=label)


def error_code(output: str) -> str | None:
    """The error code of a herdr call's JSON answer (`{"error": {"code": ...}}`), None when it has none."""
    with contextlib.suppress(json.JSONDecodeError, AttributeError):
        code = (json.loads(output).get("error") or {}).get("code")
        return code if isinstance(code, str) else None
    return None


def pane_run(pane: str, command: str) -> None:
    """Type a command into the pane's shell (`herdr pane run` answers with no JSON on success).

    A new tab's shell may not have its line editor up yet: the terminal is still in canonical mode, and herdr
    refuses a line longer than its limit (1024 bytes on macOS) with `pane_send_failed`, sending nothing, and says
    to wait for the shell prompt and retry. That refusal is retried with a bounded backoff (START_READY_S in all);
    any other failure, or the refusal past the bound, is a LaneError at once."""
    deadline = time.monotonic() + START_READY_S
    pause = 0.25
    while True:
        try:
            result = subprocess.run(herdr_argv(("pane", "run", pane, command)), capture_output=True, text=True,
                                    timeout=CALL_S, stdin=subprocess.DEVNULL)
        except (OSError, subprocess.SubprocessError) as error:
            raise LaneError(f"herdr pane run {pane}: {error}") from None
        if result.returncode == 0:
            return
        output = result.stderr or result.stdout
        code = error_code(output)
        if code == "pane_send_failed" and time.monotonic() + pause < deadline:
            time.sleep(pause)
            pause = min(pause * 2, 2.0)
            continue
        detail = (f"{code}: " if code else "") + " ".join(output.split())[-200:]
        raise LaneError(f"herdr pane run {pane} failed (exit {result.returncode}: {detail})")


def until_args(until: tuple[str, ...] | None) -> list[str]:
    return [arg for state in until or () for arg in ("--until", state)]


class HerdrStream:
    """Herdr's event bus (herdr_events) for a follower, as normalized events; `wake_on` lets a Waker
    (events.py) end a next() at once, as on RexStream."""

    waker: object | None = None

    def __init__(self, panes: list[str]) -> None:
        subscriptions = [{"type": "pane.agent_status_changed", "pane_id": pane} for pane in panes]
        subscriptions += [{"type": "pane.exited"}, {"type": "pane.closed"}, {"type": "pane.moved"}]
        path = events_socket()
        if path is None:
            raise EVENTS.EventsUnavailable("no Herdr socket for this session")
        self._events = EVENTS.Subscription(subscriptions, path)

    def __enter__(self) -> HerdrStream:
        return self

    def wake_on(self, waker: object) -> None:
        """Let `waker` end a next() at once (with no event); not with a herdr_events copy that predates it
        (the follower then keeps its short tick: Held.wakes)."""
        if hasattr(self._events, "wake_on"):
            self._events.wake_on(waker)
            self.waker = waker

    def __exit__(self, *_: object) -> None:
        self._events.close()

    def next(self, timeout: float) -> Event | None:
        event = self._events.next(timeout)
        if event is None:
            return None
        name = str(event.get("event")).replace(".", "_")
        data = event.get("data") or {}
        pane = EVENTS.pane_of(event)
        if name in EXITS:
            # A move's event names the pane by its new ID (data.pane.pane_id) and the old one as
            # data.previous_pane_id; within a workspace the ID stays, across workspaces it changes
            # (herdr 0.9.5, live). Re-resolve the lanes it names.
            return Event("changed", cast("set[str]", {pane, data.get("previous_pane_id")} - {None}),
                         moved=name == "pane_moved")
        return Event("state", cast("set[str]", {pane} - {None}), state=data.get("agent_status"))


class HerdrBackend:
    name = "herdr"
    label = "Herdr"
    unresponsive = "herdr_unresponsive"
    # A look gives a restarted harness its lane name back (restore_identity): `send` looks first.
    restores_identity = True
    capabilities = mux_shared.CAPABILITIES["herdr"]  # docs/mux.md, Capability differences

    # identity ---------------------------------------------------------------------------------------

    def own_pane(self) -> dict:
        panes = herdr_json("pane", "list", local=True).get("panes") or []
        # The session each harness exports (agy: its conversation), as lane_session.py reads them.
        sessions = {os.environ.get(key) for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID",
                                                    "ANTIGRAVITY_CONVERSATION_ID")} - {None, ""}
        own = [pane for pane in panes if (pane.get("agent_session") or {}).get("value") in sessions]
        if len(own) != 1:
            own = [pane for pane in panes if pane.get("pane_id") == os.environ.get("HERDR_PANE_ID")]
        if len(own) != 1:
            raise LaneError("cannot find your own Herdr pane: no pane carries your agent session (Herdr learns it "
                            "from its harness hook; Codex runs hooks only once they are trusted) and HERDR_PANE_ID="
                            f"{os.environ.get('HERDR_PANE_ID') or '(unset)'} is not a live pane (a shared Codex "
                            "app-server inherits it from another pane). Pass --workspace <id> from `herdr workspace list`.")
        return own[0]

    def own_pane_env(self) -> str | None:
        return os.environ.get("HERDR_PANE_ID") or None

    def resolve_workspace(self, value: str) -> str:
        """`--workspace`: the ID of the Herdr workspace with that ID or label (on the pinned machine, if any)."""
        rows = herdr_json("workspace", "list").get("workspaces") or []
        return pick_workspace(rows, value, "workspace_id", "Herdr workspace", "herdr workspace list")

    def panes(self, local: bool = False) -> list[dict]:
        return herdr_json("pane", "list", local=local).get("panes") or []

    # agents -----------------------------------------------------------------------------------------

    def look(self, lane: str, *, restore: bool = True,
             record: dict | None = None) -> tuple[str | None, str | None, str | None, str | None]:
        """(pane, state, error, note) of the lane's agent now; the lane may be an agent name or a pane ID."""
        try:
            agent = herdr_json("agent", "get", lane)["agent"]
        except LaneError as error:
            code = re.search(r"\(([^()]*)\)$", str(error))
            code = code.group(1) if code else str(error)
            if code != "agent_not_found" or not restore or not self.restore_identity(lane, record):
                return None, None, code, None
            try:
                agent = herdr_json("agent", "get", lane)["agent"]
            except LaneError:
                return None, None, code, None
        return agent.get("pane_id"), agent.get("agent_status"), None, None

    def restore_identity(self, lane: str, record: dict | None = None) -> bool:
        """Give the lane's name back to the agent in its pane: Herdr clears an agent's name when it
        exits, so a harness restarted in the lane's pane is otherwise no longer the lane.

        Only the recorded pane counts (a label is no proof: autoname labels any pane in the lane's
        worktree like the lane), and only an unnamed agent is renamed. True when the name is back.
        """
        if not LANE_NAME.fullmatch(lane):
            return False
        if record is None:
            record = lane_record(lane)
        for pane in [record["pane_id"]] if record.get("pane_id") else []:
            try:
                agent = herdr_json("agent", "get", pane)["agent"]
            except (LaneError, KeyError, TypeError):
                continue
            if agent.get("name"):
                continue  # another agent's name: never taken
            try:
                herdr_json("agent", "rename", pane, lane)
            except LaneError:
                return False
            log(state_path(lane, ".log"), f"restored the agent name {lane} in pane {pane} (its harness restarted)")
            return True
        return False

    def agent_name(self, pane: str, local: bool = False) -> str | None:
        """The name of the agent in a pane (`start` names a lane's agent after the lane); raises LaneError."""
        return herdr_json("agent", "get", pane, local=local)["agent"].get("name")

    def named_agent(self, name: str) -> str | None:
        """The pane of a live agent called `name`, None when there is none."""
        try:
            agent = herdr_json("agent", "get", name)["agent"]
        except LaneError:
            return None
        return agent.get("pane_id")

    def wait_state(self, target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
        """`herdr agent wait`: (state, None) once it is one of `until` (None: settled), else (None, error), as
        Rex's wait_state answers: a gone agent is pane_gone, and a settled wait on a harness error on its screen
        is ("failed", that line), as the engine judges it."""
        state, error = herdr("agent", "wait", target, *until_args(until), "--timeout", str(timeout_ms))
        if error == "agent_not_found":
            return None, "pane_gone"
        if until is None and state in ("idle", "done"):
            from .engine import harness_error  # the engine imports the backends' api
            if failure := harness_error(self.screen_lines(target) or []):
                return "failed", failure
        return state, error

    def submit(self, lane: str, text: str) -> tuple[str | None, str, str | None]:
        """Submit; return (blocking message or None, note for the outcome, what the submission showed:
        working or blocked as `herdr agent prompt --wait` saw it, unconfirmed on a stall or timeout; None when
        nothing was sent)."""
        state, error = herdr("agent", "prompt", lane, text, "--wait", "--until", "working",
                             "--until", "blocked", "--timeout", str(SUBMIT_MS))
        if state:
            return None, "", "blocked" if state == "blocked" else "working"
        if error in ("agent_prompt_stalled", "timeout"):
            return (None, f" The submission showed no activity ({error}); it may still have been delivered: inspect "
                    "before resending.", "unconfirmed")
        if error == "agent_blocked":
            return f"Herdr lane {lane} is waiting on a dialog, nothing was sent. Read the dialog in full.", "", None
        return f"Herdr lane {lane}: the prompt failed ({error}). Inspect the lane and its pane.", "", None

    def screen_lines(self, name: str) -> list[str] | None:
        """The lane's screen (on its machine), lines with runs of spaces collapsed; None if unreadable (a failed
        read, as Rex's capture_lines: never herdr's error answer as the screen). Read as screen_text reads it."""
        text, _ = self.screen_text(name, None)
        if text is None:
            return None
        # Status lines are padded to the terminal width: collapse runs of spaces first.
        return [" ".join(line.split()) for line in text.splitlines() if line.strip()]

    def screen_text(self, lane: str, lines: int | None) -> tuple[str | None, str | None]:
        """The lane's recent screen from this machine's Herdr (or the lane machine's through `herdr --machine`,
        when MACHINE is set): (text, None) or (None, error). By name first, then by its recorded pane."""
        targets = [lane] + [pane for pane in [lane_record(lane).get("pane_id")] if pane and pane != lane]
        error = None
        for target in targets:
            argv = herdr_argv(("agent", "read", target, "--source", "recent-unwrapped",
                               *(["--lines", str(lines)] if lines else [])))
            try:
                result = subprocess.run(argv, capture_output=True, text=True, timeout=CALL_S,
                                        stdin=subprocess.DEVNULL)
            except subprocess.TimeoutExpired:
                return None, "herdr_unresponsive"
            except OSError as failure:
                return None, str(failure)
            if result.returncode == 0:
                return result.stdout, None
            try:
                error = (json.loads(result.stdout or result.stderr).get("error") or {}).get("code")
            except (ValueError, AttributeError):
                error = None
            error = error or " ".join((result.stderr or result.stdout).split())[-200:] or f"exit {result.returncode}"
        return None, error

    def send_keys(self, target: str, *keys: str) -> None:
        herdr_json("agent", "send-keys", target, *keys)

    def shell_pid(self, pane: str) -> int:
        """The pid of the pane's shell (the harness runs below it); LaneError, KeyError or ValueError when unknown."""
        return int(herdr_json("pane", "process-info", "--pane", pane)["process_info"]["shell_pid"])

    # lifecycle --------------------------------------------------------------------------------------

    def open_lane(self, name: str, workspace: str, cwd: str, created: dict | None, *, moved_cwd: bool,
                  env: dict[str, str], argv: list[str], generation: str) -> dict:
        """The lane's tab and pane, labeled after the lane: {"tab": {"tab_id"}, "root_pane": {"pane_id"}}.

        `created` is a just-created project workspace (its first tab is the lane's, created with the lane
        marker); `moved_cwd` says its shell must move to cwd (a new worktree). A new tab's shell gets the lane
        marker in its environment when it is created (`--env`), so it starts as a lane's shell: zsh turns the
        direnv hook off and no `.envrc` loads before start_agent's export, or the harness would inherit it.
        env, argv and generation are for start_agent."""
        made = not created  # a tab this call creates: closed again when a step after it fails (the caller
        # already holds a created workspace's root pane and closes it on failure)
        if created:  # a new project workspace: its first tab is the lane's
            herdr_json("tab", "rename", created["tab"]["tab_id"], name)
            if moved_cwd:  # it opened in the repository: move its shell to the worktree
                pane_run(created["root_pane"]["pane_id"], f" cd {shlex.quote(cwd)}")
        else:
            created = herdr_json("tab", "create", "--workspace", workspace, "--label", name,
                                 "--cwd", cwd, *[flag for key in LANE_MARK_KEYS[:1] if key in env
                                                 for flag in ("--env", f"{key}={env[key]}")], "--no-focus")
        try:
            herdr_json("pane", "rename", created["root_pane"]["pane_id"], name)
        except LaneError:
            if made:  # nothing runs in it yet: never leak it (Rex's open_lane closes its block the same way)
                with contextlib.suppress(LaneError):
                    self.close_pane(created["root_pane"]["pane_id"])
            raise
        return created

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None:
        """Start the lane's harness (argv: its CLI, then its arguments) in its pane, named after the lane.
        LaneError "agent_not_ready" when it runs but stops on a dialog; any other LaneError when it did not start."""
        # The lane marker, inherited by the harness: hooks key on it, and a lane cannot orchestrate. Then the
        # lane's own harness defaults (a lean Claude lane), in the same export, and the exec-time guard (shims
        # and pre-push hook, set up after the export it keys on): one pane run.
        extra = {key: value for key, value in env.items() if key not in LANE_MARK_KEYS}
        # Each value quoted for the shell (Rex passes them as argv); an empty one stays bare (`KEY=`).
        def word(value: str) -> str:
            return shlex.quote(value) if value else ""
        pane_run(pane, " export" + "".join(f" {key}={word(env[key])}" for key in LANE_MARK_KEYS if key in env)
                 + "".join(f" {key}={word(value)}" for key, value in extra.items()) + "; " + lane_env_line(name))
        # A new tab's shell may still be starting (profile, direnv): retry a busy pane briefly.
        deadline = time.monotonic() + START_READY_S
        while True:
            try:
                herdr_json("agent", "start", name, "--kind", kind, "--pane", pane, "--timeout", "90000",
                           "--", *argv[1:])  # Herdr runs the kind's own CLI: only its arguments
                return
            except LaneError as error:
                if "agent_pane_busy" in str(error) and time.monotonic() < deadline:
                    time.sleep(0.5)
                    continue
                if str(error).endswith("(pane_not_found)"):  # the start line exited the shell (lane_env_line)
                    raise LaneError(f"{error}: the lane's shell exited before its harness started, as it does when "
                                    "the lane's exec-time guard cannot be set up there (fail closed; the cause is "
                                    f"in the lane's log on its machine): {GUARD_SETUP_FAILED}") from None
                raise

    def close_pane(self, pane: str) -> None:
        """Close a pane; LaneError (ending in "(pane_not_found)" for a pane already gone) otherwise."""
        herdr_json("pane", "close", pane)

    def notify(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
        """A Herdr notification on this machine: None when shown, else why not (OSError and
        SubprocessError propagate, as each caller handles them its own way)."""
        shown = subprocess.run(["herdr", "notification", "show", title, "--body", body,
                                *(["--sound", "request"] if sound else [])],
                               capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        return None if shown.returncode == 0 else f"exit {shown.returncode}"

    # events -----------------------------------------------------------------------------------------

    def events_unavailable(self) -> str | None:
        """Why this backend's event stream cannot be used here (None: it can); EventsUnavailable may still
        come from subscribe."""
        if EVENTS is None:
            return "herdr_events is not installed"
        return None

    def check_events(self) -> None:
        """Raise EventsUnavailable when the event stream cannot be used: without herdr_events or without the
        socket (before any lane is read, as the follower always did)."""
        if EVENTS is None:
            raise EventsUnavailable("herdr_events is not available")
        socket = events_socket()
        if not socket or not socket.exists():
            raise EVENTS.EventsUnavailable(f"no Herdr socket at {socket}")

    def subscribe(self, panes: list[str]) -> HerdrStream:
        """The event stream about these panes; raises EventsUnavailable when the server refuses it."""
        return HerdrStream(panes)
