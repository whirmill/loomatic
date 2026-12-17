"""The Herdr provider (mux_provider.Provider): a thin adapter over the herdr CLI (docs/mux.md, Providers).

A pane is a Herdr pane (`w1:p2`). open_pane creates a tab labeled `label` (its pane labeled the same) without
focus, and types the command into the tab's shell, which execs it (`exec env K=V ... argv`): the shell's PID is then
the program's, and the pane's identity. Herdr reuses pane IDs (w1:p2 after a restart) and herdr-layout moves panes to
new IDs, so a recorded pane is the program's only with its label and its shell PID both (locate follows a moved one by
them; an ID alone never closes a pane). notify is a Herdr notification (it reaches SSH clients too); sidebar_status is
display metadata (a title, a state label): Herdr shows no program status for a pane that is not an agent (no
program-status capability). Standard library only.
"""
from __future__ import annotations

import contextlib
import json
import os
import re
import shlex
import shutil
import subprocess
from collections.abc import Mapping
from pathlib import Path
from typing import Any, Self, cast

import mux_shared
from mux_provider import (EVENTS_UNAVAILABLE, ErrorFactory, code_of, coded_error, Event, EventStream, Host, HostListing, Ids, Pane, ProviderError, host_listing_json,
                          Wakeup, pick_workspace)

try:
    import herdr_events
except Exception:  # a broken copy must not break its callers: no event stream (they poll)
    herdr_events = None  # type: ignore[assignment]

CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
NOTIFY_MAX = 400  # characters of a notification's body
TITLE_MAX = 160  # characters of a pane's title
DESCRIBE_S = 3.0  # describe()'s bound: a notice never waits on Herdr
CALL_S = 30.0
STATUS_S = 5.0  # sidebar_status's bound: display only
HOSTS_COMMAND = "herdr machine list"
HOSTS_ARGS = ("machine", "list", "--json")
DEFAULT_SOCKET = ".config/herdr/herdr.sock"  # under $HOME: the default session's socket (herdr_events.socket_path)
UNUSABLE_CHARS = re.compile(r"[\s\x00-\x1f\x7f]")  # in an SSH target: whitespace or a control character


def usable_target(target: object) -> str | None:
    """target when ssh can take it as its destination argument: a string, stripped, not blank, not option-like,
    without whitespace or a control character (a NUL would make subprocess refuse the whole argv); else None."""
    if not isinstance(target, str):
        return None
    target = target.strip()
    return target if target and not target.startswith("-") and not UNUSABLE_CHARS.search(target) else None


def herdr_hosts_of(data: Any) -> list[Host] | None:
    """The saved machines of `herdr machine list --json`'s output ([{"id", "label", "target", "enabled", ...}]);
    None when it is not that shape (a JSON null too). Only the rows with a `target` are machines to drive; a row's
    name is its label, else its id, else its target; a target ssh cannot take as its destination (usable_target) is
    listed with `ssh_target` None and the reason in `unusable`."""
    if not isinstance(data, list):
        return None
    hosts = []
    for row in data:
        if not isinstance(row, dict) or not row.get("target"):
            continue
        target = usable_target(row["target"])
        hosts.append(Host("herdr", str(row.get("label") or row.get("id") or row["target"]),
                          str(row["id"]) if row.get("id") is not None else None, bool(row.get("enabled", True)),
                          target, None if target else "its SSH target is not usable"))
    return hosts


EXITS = ("pane_exited", "pane_closed", "pane_moved")


class HerdrStream:
    """Herdr's event bus (herdr_events, over the server's socket `socket`) about some panes, as Events; `wake_on` lets
    a Wakeup end a next() at once. Its failures (no herdr_events module, no socket, a refused or dropped subscription)
    are `error(message, EVENTS_UNAVAILABLE)`."""

    waker: Wakeup | None = None
    error: ErrorFactory = ProviderError
    prefix = "herdr events: "  # what its failures' messages start with (the lane engine's stream says it its own way)

    def __init__(self, panes: list[str], socket: Path | None, error: ErrorFactory = ProviderError) -> None:
        self.error = error
        if herdr_events is None:
            raise coded_error(error, f"{self.prefix}herdr_events is not available", EVENTS_UNAVAILABLE)
        if socket is None:
            raise coded_error(error, f"{self.prefix}no Herdr socket for this session", EVENTS_UNAVAILABLE)
        subscriptions = [{"type": "pane.agent_status_changed", "pane_id": pane} for pane in panes]
        subscriptions += [{"type": "pane.exited"}, {"type": "pane.closed"}, {"type": "pane.moved"}]
        try:
            self._events = herdr_events.Subscription(subscriptions, socket)
        except (herdr_events.EventsUnavailable, OSError) as failure:
            raise coded_error(error, f"{self.prefix}{failure}", EVENTS_UNAVAILABLE) from None

    def __enter__(self) -> Self:
        return self

    def wake_on(self, waker: Wakeup) -> None:
        """Let `waker` end a next() at once (with no event); not with a herdr_events copy that predates it
        (the follower then keeps its short tick: following.Held.wakes)."""
        if hasattr(self._events, "wake_on"):
            self._events.wake_on(waker)
            self.waker = waker

    def __exit__(self, *_: object) -> None:
        self._events.close()

    def next(self, timeout: float) -> Event | None:
        assert herdr_events is not None  # __init__ refused without it
        try:
            event = self._events.next(timeout)
        except (herdr_events.EventsUnavailable, OSError) as failure:
            raise coded_error(self.error, f"{self.prefix}{failure}", EVENTS_UNAVAILABLE) from None
        if event is None:
            return None
        name = str(event.get("event")).replace(".", "_")
        data = event.get("data") or {}
        pane = herdr_events.pane_of(event)
        if name in EXITS:
            # A move's event names the pane by its new ID (data.pane.pane_id) and the old one as
            # data.previous_pane_id; within a workspace the ID stays, across workspaces it changes
            # (herdr 0.9.5, live). Re-resolve the panes it names.
            return Event("changed", cast("set[str]", {pane, data.get("previous_pane_id")} - {None}),
                         moved=name == "pane_moved")
        return Event("state", cast("set[str]", {pane} - {None}), state=data.get("agent_status"))


class HerdrProvider:
    """mux_provider.Provider over the herdr CLI, for one tool's seam."""

    name = "herdr"
    label = "Herdr"
    place = "tab"
    workspace_metavar = "WORKSPACE"
    pane_env = "HERDR_PANE_ID"
    pane_noun = "pane"
    id_keys: tuple[str, ...] = ("pane_id", "tab_id", "workspace_id")
    capabilities: frozenset[mux_shared.Capability] = mux_shared.backend_capabilities("herdr")

    def __init__(self, tool: str = "mux-job", error: ErrorFactory = ProviderError) -> None:
        self.tool = tool
        self.error = error
        # A tool with a seam names its herdr there (MUX_JOB_HERDR); the others take Herdr's own HERDR_BIN_PATH.
        self.cli_names = mux_shared.SEAMS[tool]["herdr"].cli_env if tool in mux_shared.SEAMS else ("HERDR_BIN_PATH",)

    # the CLI ----------------------------------------------------------------------------------------------

    def binary(self) -> str:
        """The first of the seam's variables that is set, else herdr on PATH."""
        for name in self.cli_names:
            if os.environ.get(name):
                return os.environ[name]
        found = shutil.which("herdr")
        if found:
            return found
        hint = f"set {self.cli_names[0]} to its CLI" if self.cli_names else "put herdr on PATH"
        raise self.error(f"herdr not found: install Herdr, or {hint}", None)

    def argv(self, args: tuple[str, ...] | list[str]) -> list[str]:
        """The argv of one herdr call: this seam's herdr (the lane engine's provider takes the lane's route)."""
        return [self.binary(), *args]

    def herdr(self, *args: str, timeout: float = CALL_S) -> dict[str, Any]:
        """One herdr call: its `result`, or the tool's error with Herdr's error code as the message's tail."""
        try:
            done = subprocess.run(self.argv(args), stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                  timeout=timeout, check=False)
        except (OSError, subprocess.TimeoutExpired) as error:
            raise self.error(f"herdr {' '.join(args[:2])}: {error}", None) from None
        try:
            payload = json.loads(done.stdout or done.stderr or "{}")
        except json.JSONDecodeError:
            payload = {}
        if not isinstance(payload, dict):
            payload = {}
        if done.returncode == 0:
            result = payload.get("result")
            return result if isinstance(result, dict) else {}
        found = payload.get("error")
        detail: dict[str, Any] = found if isinstance(found, dict) else {}
        code = detail.get("code") or (done.stderr.strip().splitlines() or [f"exit {done.returncode}"])[0]
        raise coded_error(self.error, f"herdr {' '.join(args[:2])} failed ({code})", str(code))

    def pane_info(self, pane: str) -> dict[str, Any] | None:
        """`herdr pane get`'s pane, or None when there is no such pane."""
        try:
            return self.herdr("pane", "get", pane).get("pane") or {}
        except Exception as error:
            if code_of(error) == "pane_not_found":
                return None
            raise

    def pane_pid(self, pane: str) -> int | None:
        """The pane's shell PID (its identity), None when Herdr cannot say."""
        try:
            pid = (self.herdr("pane", "process-info", "--pane", pane).get("process_info") or {}).get("shell_pid")
        except Exception:  # noqa: BLE001 - no PID is no identity
            return None
        return pid if isinstance(pid, int) and not isinstance(pid, bool) and pid > 0 else None

    def owned(self, ids: Mapping[str, Any], pane: str, found_label: object, label: str) -> bool:
        """Whether `pane` is the recorded one: labeled `label` and its shell the recorded one (pane_pid). A pane
        labeled so whose shell Herdr cannot name is the provider's error (it cannot tell), never a guess."""
        pid = ids.get("pane_pid")
        if not (isinstance(pid, int) and not isinstance(pid, bool) and pid > 0 and found_label == label):
            return False
        shell = self.pane_pid(pane)
        if shell is None and self.pane_info(pane) is not None:
            raise self.error(f"cannot verify shell identity for {pane}; inspect it before retrying", None)
        return shell == pid

    # identity and workspaces ------------------------------------------------------------------------------

    def own_ids(self) -> Ids:
        """This process's pane, and its PID as the pane's shell's: true only for a process the pane's shell exec'd
        (open_pane's program, mux-job's runner); a child of it must not record pane_pid."""
        pane = os.environ.get("HERDR_PANE_ID")
        return {"pane_id": pane, "pane_pid": os.getpid()} if pane else {}

    def own_workspace(self) -> str:
        pane = os.environ.get("HERDR_PANE_ID")
        if not pane:
            raise self.error("not in a Herdr pane (HERDR_PANE_ID is unset): pass --workspace (an ID or a label)",
                             None)
        try:
            workspace = (self.herdr("pane", "get", pane).get("pane") or {}).get("workspace_id")
        except Exception as error:  # noqa: BLE001 - said with the fix
            raise self.error(f"cannot tell your Herdr workspace ({error}); pass --workspace ID", None) from None
        if not workspace:
            raise self.error("cannot tell your Herdr workspace (herdr pane get names none); pass --workspace ID", None)
        return str(workspace)

    def resolve_workspace(self, target: str) -> str:
        """A workspace by ID, else by its one label (`tab create` takes an ID)."""
        return pick_workspace(self.herdr("workspace", "list").get("workspaces"), target, "workspace_id",
                              "Herdr workspace", "herdr workspace list", self.error)

    def workspaces(self) -> dict[str, str]:
        rows = self.herdr("workspace", "list").get("workspaces") or []
        return {str(row["workspace_id"]): str(row.get("label") or "") for row in rows
                if isinstance(row, dict) and row.get("workspace_id")}

    def server_socket(self) -> Path | None:
        """The socket of the Herdr session this provider's calls reach (HERDR_SOCKET_PATH, else the default one when
        it exists), with or without herdr_events."""
        if herdr_events is not None:
            return herdr_events.socket_path()
        named = os.environ.get("HERDR_SOCKET_PATH")
        if named:
            return Path(named)
        default = Path.home() / DEFAULT_SOCKET
        return default if default.exists() else None

    def server_socket_gap(self) -> str:
        """Why server_socket found none (the error's reason)."""
        return f"HERDR_SOCKET_PATH is unset and there is no ~/{DEFAULT_SOCKET}"

    def server_id(self) -> str:
        """The session's socket path (its pane IDs are unique only within it)."""
        socket = self.server_socket()
        if socket is None:
            raise self.error(f"cannot tell the Herdr server: no session socket ({self.server_socket_gap()})", None)
        return str(socket.expanduser().resolve())

    def pane_instance(self, pane: str) -> str | None:
        """`<shell PID>@<its start, epoch seconds>`: Herdr reuses pane IDs, but not a live shell's PID, and a PID used
        again has another start time; a pane herdr-layout moves keeps its shell, so its instance."""
        try:
            info = self.herdr("pane", "process-info", "--pane", pane).get("process_info") or {}
        except Exception as error:
            if code_of(error) == "pane_not_found":
                return None
            raise
        pid = info.get("shell_pid") if isinstance(info, dict) else None
        if not (isinstance(pid, int) and not isinstance(pid, bool) and pid > 0):
            raise self.error(f"cannot tell the instance of {pane}: Herdr names no shell PID for it", None)
        alive, started = mux_shared.pid_identity(pid)
        if not alive:
            return None  # its shell is gone: so is the pane, whatever holds its ID next
        epoch = mux_shared.parse_lstart(started)
        if epoch is None:
            raise self.error(f"cannot tell the instance of {pane}: no start time for its shell {pid} (ps)", None)
        return f"{pid}@{epoch}"

    # panes ------------------------------------------------------------------------------------------------

    def typed_line(self, argv: list[str], env: Mapping[str, str]) -> str:
        return ("exec env " + " ".join(shlex.quote(f"{key}={value}") for key, value in env.items()) + " "
                + shlex.join(argv))

    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        line = self.typed_line(argv, env)
        created = self.herdr("tab", "create", "--workspace", workspace, "--label", label, "--cwd", str(cwd),
                             "--no-focus")
        pane = str((created.get("root_pane") or {}).get("pane_id") or "")
        tab = str((created.get("tab") or {}).get("tab_id") or "")
        if not pane:
            raise self.error("herdr tab create returned no pane", None)
        try:
            self.herdr("pane", "rename", pane, label)
            # The shell's PID is the pane's identity (pane IDs are reused): no PID, no pane, as nothing could ever
            # prove the tab is this program's to close.
            pid = self.pane_pid(pane)
            if pid is None:
                raise self.error(f"herdr pane process-info names no shell for {pane}", None)
            self.herdr("pane", "run", pane, line)
        except Exception:
            with contextlib.suppress(Exception):
                self.herdr("pane", "close", pane)  # just created by this call: its ID is still the new tab's
            raise
        return {"workspace_id": workspace, "tab_id": tab, "pane_id": pane, "pane_pid": pid}

    def open_workspace(self, workspace_label: str, label: str, cwd: Path, argv: list[str],
                       env: Mapping[str, str]) -> Ids:
        """`workspace create` (no focus), the pane's tab opened in it (open_pane), then the workspace's initial idle
        shell pane closed, whether the tab opened or not."""
        made = self.herdr("workspace", "create", "--label", workspace_label, "--cwd", str(cwd), "--no-focus")
        found = made.get("workspace")
        workspace = str(found.get("workspace_id") or "") if isinstance(found, dict) else ""
        root = made.get("root_pane")
        idle = str(root.get("pane_id") or "") if isinstance(root, dict) else ""
        try:
            if not workspace:
                raise self.error("herdr workspace create returned no workspace_id", None)
            return self.open_pane(workspace, label, cwd, argv, env)
        finally:
            if idle:
                with contextlib.suppress(Exception):
                    self.herdr("pane", "close", idle)

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        """The recorded pane if it is still the program's, else (herdr-layout moved it: a new ID) the pane labeled
        `label` whose shell is the recorded one: the IDs where it is now; None when it is gone."""
        pane = ids.get("pane_id")
        if not pane:
            return None
        info = self.pane_info(str(pane))
        if info is not None and self.owned(ids, str(pane), info.get("label"), label):
            # Herdr 0.9.5 still answers a moved pane's former ID with the pane as it is now: where it is.
            return self.moved(ids, {"pane_id": info.get("pane_id") or pane, **info})
        for row in self.labeled(label):
            other = str(row.get("pane_id") or "")
            if other and other != pane and self.owned(ids, other, row.get("label"), label):
                return self.moved(ids, row)
        return None

    @staticmethod
    def moved(ids: Mapping[str, Any], row: Mapping[str, Any]) -> Ids:
        return {**ids, "pane_id": str(row["pane_id"]), "tab_id": row.get("tab_id") or ids.get("tab_id"),
                "workspace_id": row.get("workspace_id") or ids.get("workspace_id")}

    def labeled(self, label: str) -> list[dict[str, Any]]:
        return [row for row in self.herdr("pane", "list").get("panes") or []
                if isinstance(row, dict) and row.get("label") == label]

    def pane_alive(self, pane: str) -> bool:
        return self.pane_info(pane) is not None

    def pane_busy(self, pane: str) -> bool:
        """Whether a foreground process of the pane is not its shell (`pane process-info`)."""
        try:
            info = self.herdr("pane", "process-info", "--pane", pane).get("process_info") or {}
        except Exception as error:
            if code_of(error) == "pane_not_found":
                return False
            raise
        shell = info.get("shell_pid")
        return any(isinstance(row, dict) and row.get("pid") != shell for row in info.get("foreground_processes") or [])

    def list_panes(self, workspace: str | None = None) -> list[Pane]:
        """The panes of `workspace` (`pane list` answers for every workspace; each row names its own), every pane
        when None."""
        return [Pane(str(row.get("pane_id") or "") or None, row.get("label"), row.get("tab_id"),
                     row.get("workspace_id")) for row in self.herdr("pane", "list").get("panes") or []
                if isinstance(row, dict) and (workspace is None or row.get("workspace_id") == workspace)]

    def close_pane(self, pane: str) -> None:
        try:
            self.herdr("pane", "close", pane)
        except Exception as error:
            if code_of(error) != "pane_not_found":
                raise

    def describe(self, pane: str) -> tuple[str, str]:
        """(workspace label, pane label), ('', '') when Herdr cannot say within DESCRIBE_S."""
        def call(*args: str) -> dict[str, Any]:
            try:
                return self.herdr(*args, timeout=DESCRIBE_S)
            except Exception:  # noqa: BLE001 - a notice names what it can
                return {}
        info = call("pane", "get", pane).get("pane") or {}
        label = str(info.get("label") or "") if isinstance(info, dict) else ""
        workspace = str(info.get("workspace_id") or "") if isinstance(info, dict) else ""
        name = ""
        if workspace:
            rows = call("workspace", "list").get("workspaces") or []
            name = next((str(row.get("label") or "") for row in rows
                         if isinstance(row, dict) and row.get("workspace_id") == workspace), "")
        return name, label

    # input and screen -------------------------------------------------------------------------------------

    def send_text(self, pane: str, text: str) -> None:
        """`herdr pane send-text <PANE_ID> <TEXT>` (Herdr 0.9.5: literal text, no Enter)."""
        self.herdr("pane", "send-text", pane, text)

    def send_keys(self, pane: str, *keys: str) -> None:
        """`herdr pane send-keys <PANE_ID> <KEY>...` (Herdr 0.9.5)."""
        self.herdr("pane", "send-keys", pane, *keys)

    def capture(self, pane: str, lines: int | None = None) -> str:
        """The pane's recent output (`pane read`, printed as plain text)."""
        args = ["pane", "read", pane, "--source", "recent", *(["--lines", str(lines)] if lines else [])]
        try:
            done = subprocess.run(self.argv(args), stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                  timeout=CALL_S, check=False)
        except (OSError, subprocess.TimeoutExpired) as error:
            raise self.error(f"herdr pane read: {error}", None) from None
        if done.returncode != 0:
            try:
                code = (json.loads(done.stderr or done.stdout or "{}").get("error") or {}).get("code")
            except (json.JSONDecodeError, AttributeError):
                code = None
            code = str(code) if code else f"exit {done.returncode}"
            raise coded_error(self.error, f"herdr pane read failed ({code})", code)
        return done.stdout.rstrip("\n")

    # agents and events ------------------------------------------------------------------------------------

    def agent_state(self, pane: str) -> str | None:
        """The agent's status in the pane (`agent get`), None when the pane runs no agent or is gone."""
        try:
            agent = self.herdr("agent", "get", pane).get("agent") or {}
        except Exception as error:
            if code_of(error) in ("agent_not_found", "pane_not_found"):
                return None
            raise
        state = agent.get("agent_status") if isinstance(agent, dict) else None
        return str(state) if state else None

    def named_agent_state(self, name: str) -> str | None:
        """The status of the agent called `name` (`agent get` takes a name as well as a pane), None without one."""
        return self.agent_state(name)

    def events(self, panes: list[str]) -> EventStream:
        """Herdr's event bus on the socket of the session this process runs in (HerdrStream)."""
        return HerdrStream(panes, herdr_events.socket_path() if herdr_events is not None else None, self.error)

    # outputs ----------------------------------------------------------------------------------------------

    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False,
               whole: bool = False) -> None:
        """A Herdr notification: the body's first and last lines (the rest stays where the caller keeps it), at
        most NOTIFY_MAX characters; `whole`: every line, uncut. Control characters become spaces either way; never
        fails the caller."""
        lines = [line for line in body.splitlines() if line.strip()]
        text = (" ".join(lines) if whole else " … ".join(dict.fromkeys([lines[0], lines[-1]]))) if lines else ""
        text = CONTROL.sub(" ", text).strip()
        if len(text) > NOTIFY_MAX and not whole:
            text = text[:NOTIFY_MAX - 3] + "..."
        with contextlib.suppress(Exception):
            self.herdr("notification", "show", title, "--body", text, "--sound", sound)

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "",
                       title: str = "") -> None:
        """Display metadata on the pane: a title (`title`, else `text`; cleared on state clear) and, with `badge`,
        the working state's label (cleared with a child `record`'s clear). `label`: verify the pane as the one labeled
        so (locate); empty: the pane `ids` names, as it is. Display only: silent on any failure (a gone pane, no
        Herdr), bounded at STATUS_S."""
        with contextlib.suppress(Exception):
            found = self.locate(ids, label) if label else (dict(ids) if ids.get("pane_id") else None)
            if not found:
                return
            pane = str(found["pane_id"])
            if state == "clear":
                change = ["--clear-title", *(["--clear-state-labels"] if record or badge else [])]
            else:
                title = CONTROL.sub(" ", title or text).strip()[:TITLE_MAX]
                change = ["--title", title, *(["--state-label", f"working={badge}"] if badge else [])]
            self.herdr("pane", "report-metadata", pane, "--source", source, *change, timeout=STATUS_S)

    def prepare_notify(self) -> None:
        """A Herdr notification needs nothing from the caller's terminal."""

    def agent_read_hint(self, name: str, machine: str | None = None) -> str:
        """`herdr agent read` of the agent's screen, unwrapped; through `--machine` for one on a saved machine."""
        on = f" --machine {machine}" if machine else ""
        return f"herdr{on} agent read {name} --source recent-unwrapped"

    # layout -----------------------------------------------------------------------------------------------

    def layout(self, main: str) -> Any:
        """mux_herdr.layout's HerdrLayout over the server's socket (HERDR_SOCKET_PATH: a pane's, or a key command's);
        `main` is named on each call."""
        from mux_herdr.layout import Herdr, HerdrLayout

        socket_path = os.environ.get("HERDR_SOCKET_PATH")
        if not socket_path:
            raise self.error("not in Herdr (HERDR_SOCKET_PATH is unset): its layout is the server's socket API", None)
        return HerdrLayout(Herdr(socket_path))

    # machines ---------------------------------------------------------------------------------------------

    def list_hosts(self, timeout: float = 30.0, env: Mapping[str, str] | None = None) -> HostListing:
        """The saved Herdr machines (`herdr machine list --json`: herdr_hosts_of reads them): the seam's herdr, else
        herdr on env's PATH (os.defpath without one, as client.find_rex looks for rex). A tool without a seam (mux
        hosts) reads no variable, as Rex's listing reads none: never HERDR_BIN_PATH, the pane's own herdr."""
        source = os.environ if env is None else env
        names = self.cli_names if self.tool in mux_shared.SEAMS else ()
        binary = next((source[name] for name in names if source.get(name)), None)
        binary = binary or shutil.which("herdr", path=source.get("PATH", os.defpath))
        if binary is None:
            return HostListing("herdr", HOSTS_COMMAND, "missing", "herdr not found on PATH")
        data, failed = host_listing_json([binary, *HOSTS_ARGS], "herdr", HOSTS_COMMAND, timeout, source, empty=[])
        if failed is not None:
            return failed
        hosts = herdr_hosts_of(data)
        if hosts is None:
            return HostListing("herdr", HOSTS_COMMAND, "failed", f"{HOSTS_COMMAND} failed: unexpected JSON")
        return HostListing("herdr", HOSTS_COMMAND, "listed", None, tuple(hosts))

    # presentation -----------------------------------------------------------------------------------------

    def where(self, label: str, ids: Mapping[str, Any]) -> str:
        return (f"tab {label} (pane {ids.get('pane_id')}, tab {ids.get('tab_id')}, "
                f"workspace {ids.get('workspace_id')})")

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]:
        """A pane ID is Herdr-wide: `workspace` is not needed."""
        return f"pane {pane.pane_id}", f"herdr pane read {pane.pane_id} --source recent"

    def child_env(self) -> dict[str, str]:
        """The seam's variable naming this herdr, for a process the provider starts (its runner calls herdr)."""
        return {self.cli_names[0]: self.binary()} if self.cli_names else {}
