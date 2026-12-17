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
import shutil
import subprocess
import time
from collections.abc import Iterator
from contextvars import ContextVar
from pathlib import Path

from mux_herdr import provider as herdr_provider
from mux_provider import EVENTS_UNAVAILABLE

from .backend import pick_workspace
from .config import CALL_S, KNOWN_SETTLED, LANE_NAME, START_READY_S, SUBMIT_MS
from .ctx import CURRENT, stopped_with
from .errors import LaneError, StartupError
from .events import EVENTS, EventsUnavailable, provider_error  # noqa: F401 (EventsUnavailable: re-exported)
from .state import lane_record, log, state_path

# The lane marker and its allow list: a new tab's shell gets the first when it is created, the lane's export sets
# both.
LANE_MARK_KEYS = ("LOOMATIC_LANE",)

_PINNED_ROUTE: ContextVar[tuple[str, str | None] | None] = ContextVar("pinned_herdr_route", default=None)


def herdr_session(value: object) -> str:
    """Validate an explicit Herdr session (never interpret bad metadata as default)."""
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9._-]+", value) or value in (".", ".."):
        raise LaneError("missing or invalid Herdr session route")
    return value


@contextlib.contextmanager
def pinned_herdr(session: str) -> Iterator[None]:
    """The calls inside on this machine's Herdr session `session` (admission counts each session's panes)."""
    token = _PINNED_ROUTE.set((herdr_session(session), None))
    try:
        yield
    finally:
        _PINNED_ROUTE.reset(token)


_SESSION_SOCKETS: dict[str, Path | None] = {}


def events_socket() -> Path | None:
    """The socket of the Herdr event bus the current calls belong to: the pinned session's on this machine
    (`herdr session list`), else the one this process runs in (HERDR_SOCKET_PATH, else the default)."""
    route = _PINNED_ROUTE.get()
    if route is None or route[1] is not None or EVENTS is None:
        return EVENTS.socket_path() if EVENTS is not None else None
    return pinned_socket(route[0])


def pinned_socket(session: str) -> Path | None:
    """session_socket(session), asked once a process."""
    if session not in _SESSION_SOCKETS:
        _SESSION_SOCKETS[session] = session_socket(session)
    return _SESSION_SOCKETS[session]


SESSION_LIST_TIMEOUT_S = 10


def session_socket(session: str) -> Path | None:
    """The socket of Herdr session `session` on this machine (`herdr session list`, the herdr on PATH); None when
    there is no such session, or no herdr, or the list fails."""
    program = shutil.which("herdr")
    if not program:
        return None
    try:
        done = subprocess.run([program, "session", "list", "--json"], capture_output=True, text=True,
                              timeout=SESSION_LIST_TIMEOUT_S, check=False, stdin=subprocess.DEVNULL)
        rows = json.loads(done.stdout).get("sessions") if done.returncode == 0 else None
    except (OSError, subprocess.SubprocessError, ValueError, AttributeError):
        return None
    found = [row for row in rows or [] if isinstance(row, dict) and row.get("name") == session
             and isinstance(row.get("socket_path"), str) and os.path.isabs(row["socket_path"])]
    return Path(found[0]["socket_path"]) if len(found) == 1 else None


def herdr_argv(args: tuple[str, ...]) -> list[str]:
    """This machine's herdr, on the pinned session when one is (pinned_herdr)."""
    if route := _PINNED_ROUTE.get():
        return ["herdr", "--session", route[0], *args]
    return ["herdr", *args]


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


def herdr_json(*args: str, timeout: float | None = None) -> dict:
    """A herdr call's `result`, or LaneError with its error code (`local`: this machine's server; `timeout`: a
    tighter bound than call_bound's). Run as `herdr` and Rex's rex_run run theirs: no stdin (a remote op's stdin
    is its coordinator's SSH session), in CURRENT and through stopped_with (a call a wait's replacement stopped ends that wait replaced, not exit -15)."""
    try:
        with subprocess.Popen(herdr_argv(args), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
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


class HerdrStream(herdr_provider.HerdrStream):
    """The Herdr provider's event bus stream (mux_herdr.provider.HerdrStream) on the socket of the lane's Herdr
    session (events_socket: the pinned session's, else this process's); its failures are EventsUnavailable."""

    error = staticmethod(provider_error)
    prefix = ""  # the follower's log names the Herdr events already: "no Herdr events (<reason>)"

    def __init__(self, panes: list[str]) -> None:
        super().__init__(panes, events_socket(), provider_error)


class HerdrBackend(herdr_provider.HerdrProvider):
    """The lane engine's Herdr provider (mux_provider.LaneProvider): HerdrProvider's primitives on the lane's route
    (argv: herdr_argv, `--machine` or a pinned session), and a lane's agent through Herdr's own agent calls."""

    unresponsive = "herdr_unresponsive"
    # A look gives a restarted harness its lane name back (restore_identity): `send` looks first.
    restores_identity = True

    def __init__(self) -> None:
        super().__init__("lane", provider_error)

    def argv(self, args: tuple[str, ...] | list[str]) -> list[str]:
        """The lane's route (herdr_argv): its machine, or the pinned session."""
        return herdr_argv(tuple(args))

    # identity ---------------------------------------------------------------------------------------

    def server_socket(self) -> Path | None:
        """The socket of the session the lane's calls reach: the pinned one (`herdr session list`, with or without
        herdr_events), else this process's."""
        route = _PINNED_ROUTE.get()
        return pinned_socket(route[0]) if route is not None and route[1] is None else super().server_socket()

    def server_socket_gap(self) -> str:
        route = _PINNED_ROUTE.get()
        if route is not None and route[1] is None:
            return f"the pinned Herdr session {route[0]!r} has no socket in `herdr session list`"
        return super().server_socket_gap()

    def workspace_label(self, workspace: str | None) -> str | None:
        """The label of this machine's Herdr workspace `workspace` (a forwarded start opens its lane in the workspace
        labeled so on the target), None when it has none or is not listed."""
        if not workspace:
            return None
        with contextlib.suppress(LaneError):
            return next((str(row.get("label")) for row in herdr_json("workspace", "list")
                         .get("workspaces") or [] if row.get("workspace_id") == workspace and row.get("label")), None)
        return None

    def own_pane(self) -> dict:
        panes = herdr_json("pane", "list").get("panes") or []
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

    def resolve_workspace(self, target: str) -> str:
        """`--workspace`: the ID of the Herdr workspace with that ID or label (on the pinned machine, if any)."""
        rows = herdr_json("workspace", "list").get("workspaces") or []
        return pick_workspace(rows, target, "workspace_id", "Herdr workspace", "herdr workspace list")

    def panes(self) -> list[dict]:
        return herdr_json("pane", "list").get("panes") or []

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
        pane, state = agent.get("pane_id"), agent.get("agent_status")
        if state == "unknown" and pane:
            from .engine import harness_error  # the engine imports the backends' api
            if failure := harness_error(self.screen_lines(pane) or []):
                # Settled on its harness's error line: idle with that failure, as Rex's look reads one, so a wait
                # judges it FAILED and a close takes it as settled (#221).
                return pane, "idle", None, failure
        return pane, state, None, None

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

    def agent_name(self, pane: str) -> str | None:
        """The name of the agent in a pane (`start` names a lane's agent after the lane); raises LaneError."""
        return herdr_json("agent", "get", pane)["agent"].get("name")

    def named_agent(self, name: str) -> str | None:
        """The pane of a live agent called `name`, None when there is none."""
        try:
            agent = herdr_json("agent", "get", name)["agent"]
        except LaneError:
            return None
        return agent.get("pane_id")

    def failed_unknown(self, target: str) -> str | None:
        """The harness error line an `unknown` lane settled on, as look reads it (idle with that failure); None for
        any other lane, or one this look cannot read."""
        _, state, error, failure = self.look(target, restore=False)
        return failure if state == "idle" and not error else None

    def wait_state(self, target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
        """`herdr agent wait`: (state, None) once it is one of `until` (None: settled), else (None, error), as
        Rex's wait_state answers: a gone agent is pane_gone, and a settled wait on a harness error on its screen
        is ("failed", that line), as the engine judges it.

        A lane `unknown` to Herdr (a silent harness) whose screen ends on its harness's error line is idle with
        that failure, as look reads it on both backends: a settled wait is ("failed", that line) and a wait for
        idle ends idle. Herdr never ends a wait that does not name `unknown` on such a lane (plain `herdr agent
        wait` matches idle, done or blocked), so a wait for idle names it too; an `unknown` lane without an error
        line goes on waiting as asked for what is left (#221)."""
        settled = until is None
        asked = until or KNOWN_SETTLED
        blind = "idle" in asked and "unknown" not in asked
        deadline = time.monotonic() + timeout_ms / 1000
        state, error = herdr("agent", "wait", target, *until_args((*asked, "unknown") if blind else until),
                             "--timeout", str(timeout_ms))
        if state == "unknown" and "idle" in asked:
            if failure := self.failed_unknown(target):
                return ("failed", failure) if settled else ("idle", None)
            if blind:
                left = round((deadline - time.monotonic()) * 1000)
                if left <= 0:
                    return None, "timeout"
                state, error = herdr("agent", "wait", target, *until_args(until), "--timeout", str(left))
        if error == "agent_not_found":
            return None, "pane_gone"
        if settled and state in ("idle", "done"):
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

    def send_keys(self, pane: str, *keys: str) -> None:
        """Press `keys` in the lane's agent (`pane`: a pane ID, or the lane's agent name)."""
        herdr_json("agent", "send-keys", pane, *keys)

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
                    self.close_lane(created["root_pane"]["pane_id"])
            raise
        return created

    def start_agent(self, name: str, kind: str, pane: str, env: dict[str, str], argv: list[str]) -> None:
        """Start the lane's harness (argv: its CLI, then its arguments) in its pane, named after the lane.
        LaneError "agent_not_ready" when it runs but stops on a dialog; StartupError when its first screen ends on its
        harness's error line; any other LaneError when it did not start."""
        # The lane marker, inherited by the harness (hooks key on it), then the lane's own harness defaults (a lean
        # Claude lane), in the same export: one pane run.
        extra = {key: value for key, value in env.items() if key not in LANE_MARK_KEYS}
        # Each value quoted for the shell (Rex passes them as argv); an empty one stays bare (`KEY=`).
        def word(value: str) -> str:
            return shlex.quote(value) if value else ""
        pane_run(pane, " export" + "".join(f" {key}={word(env[key])}" for key in LANE_MARK_KEYS if key in env)
                 + "".join(f" {key}={word(value)}" for key, value in extra.items()))
        # A new tab's shell may still be starting (profile, direnv): retry a busy pane briefly.
        deadline = time.monotonic() + START_READY_S
        while True:
            try:
                herdr_json("agent", "start", name, "--kind", kind, "--pane", pane, "--timeout", "90000",
                           "--", *argv[1:])  # Herdr runs the kind's own CLI: only its arguments
                break
            except LaneError as error:
                if "agent_pane_busy" in str(error) and time.monotonic() < deadline:
                    time.sleep(0.5)
                    continue
                raise
        # Ready: its first screen read once, for a harness that came up on its own error line (a quota banner
        # before any prompt), which the start judges (StartupError, #221).
        from .engine import harness_error  # the engine imports the backends' api
        if failure := harness_error(self.screen_lines(name) or []):
            raise StartupError(name, failure)

    def close_lane(self, pane: str) -> None:
        """Close a pane; LaneError (ending in "(pane_not_found)" for a pane already gone) otherwise."""
        herdr_json("pane", "close", pane)

    def notice(self, title: str, body: str, *, sound: bool = True, timeout: float | None = None) -> str | None:
        """A Herdr notification on this machine: None when shown, else why not (OSError and
        SubprocessError propagate, as each caller handles them its own way)."""
        shown = subprocess.run(["herdr", "notification", "show", title, "--body", body,
                                *(["--sound", "request"] if sound else [])],
                               capture_output=True, text=True, timeout=timeout, stdin=subprocess.DEVNULL)
        return None if shown.returncode == 0 else f"exit {shown.returncode}"

    # events -----------------------------------------------------------------------------------------

    def events_unavailable(self) -> str | None:
        """Why this backend's event stream cannot be used here (None: it can); EventsUnavailable may still
        come from events()."""
        if EVENTS is None:
            return "herdr_events is not installed"
        return None

    def check_events(self) -> None:
        """Raise EventsUnavailable (code EVENTS_UNAVAILABLE) when the event stream cannot be used: without
        herdr_events or without the socket (before any lane is read, as the follower always did)."""
        if EVENTS is None:
            raise provider_error("herdr_events is not available", EVENTS_UNAVAILABLE)
        socket = events_socket()
        if not socket or not socket.exists():
            raise provider_error(f"no Herdr socket at {socket}", EVENTS_UNAVAILABLE)

    def events(self, panes: list[str]) -> HerdrStream:
        """The event stream about these panes on the lane's session (HerdrStream); EventsUnavailable when the server
        refuses it."""
        return HerdrStream(panes)
