"""The Rex provider (mux_provider.Provider): a thin adapter over the rex CLI (docs/mux.md, Providers).

A pane is a Rex block (`block:<id>`); open_pane opens a window labeled `label` with one block running the command
(`rex window new --interactive`, never focused), so list_panes lists a session's windows with their labels. Every call
runs `rex --autostart=false` (mux_rex.client: a provider never starts a Rex server), naming its block explicitly
without REX_BLOCK or REX_SESSION. Rex has no notification call: notify writes an OSC 9 notification (on the
runner's own terminal with `here`, else on the caller's remembered terminal: mux_shared.terminal_notice), and
sidebar_status an OSC 7501 program status report (the program-status capability: a root record on the program's own
terminal, or a child record on the caller's block). Standard library only.
"""
from __future__ import annotations

import base64
import contextlib
import json
import os
import re
import sys
from collections.abc import Mapping
from pathlib import Path
from typing import Any

import mux_shared
from mux_provider import ErrorFactory, Event, EventStream, Host, HostListing, Ids, Pane, ProviderError, host_listing_json
from mux_rex import client

CONTROL = re.compile(r"[\x00-\x1f\x7f-\x9f]")
DESCRIBE_S = 3.0  # describe()'s bound: a notice never waits on Rex
STATUS_MAX = 400  # characters of an OSC 7501 message
HOSTS_COMMAND = "rex hosts"
HOSTS_ARGS = ("hosts", "--json", "--autostart=false", "--timeout=10s")
SHIM_WITHOUT_APP = 127  # the managed rex shim's exit status without Rex.app: no Rex at all


def rex_hosts_of(data: Any) -> list[Host] | None:
    """The saved hosts of `rex hosts --json`'s output; None when it is not that shape."""
    if data is None:
        return []
    if not isinstance(data, dict):
        return None
    rows = data.get("hosts")
    if rows is None:
        return []
    if not isinstance(rows, list):
        return None
    hosts = []
    for outer in rows:
        if not isinstance(outer, dict):
            continue
        row = outer["host"] if isinstance(outer.get("host"), dict) else outer
        if outer.get("this_machine") is True or row.get("this_machine") is True or not row.get("label"):
            continue
        endpoints = row.get("endpoints")
        endpoints = [item for item in endpoints if isinstance(item, str)] if isinstance(endpoints, list) else []
        target = next((found for found in map(client.ssh_target, endpoints) if found), None)
        unusable = None
        if not target:
            shown = ", ".join(endpoints)[:200] or "none"
            unusable = f"no ssh:// endpoint to drive it over SSH (endpoints: {shown})"
        hosts.append(Host("rex", str(row["label"]), str(row["id"]) if row.get("id") is not None else None,
                          bool(row.get("enabled", not row.get("disabled", False))), target, unusable))
    return hosts


def program_status(state: str, msg: str = "", app: str = "", record: str | None = None) -> str:
    """An OSC 7501 report: the root record, or the child record `record` (base64 msg, one line, within the
    protocol's limits)."""
    pairs = [f"state={state}"]
    if state != "clear":
        pairs.append(f"app={app}")
    if record:
        pairs.append(f"id={record}")
    if state != "clear":
        text = CONTROL.sub(" ", msg).strip()
        if text:
            if len(text) > STATUS_MAX:
                text = text[:STATUS_MAX - 3] + "..."
            pairs.append("msg=" + base64.b64encode(text.encode()).decode())
    return f"\x1b]7501;{':'.join(pairs)}\x1b\\"


def write_terminal(sequence: str) -> None:
    """Write an escape sequence to the caller's block's terminal (mux_shared.notice_terminal: a terminal device this
    user owns); silent on any failure."""
    path = mux_shared.notice_terminal()
    if not path or not path.startswith("/dev/"):
        return
    with contextlib.suppress(OSError):
        import stat

        seen = os.lstat(path)
        if not stat.S_ISCHR(seen.st_mode):
            return
        fd = os.open(path, os.O_WRONLY | os.O_NOCTTY | os.O_NONBLOCK)
        try:
            opened = os.fstat(fd)
            if os.isatty(fd) and opened.st_uid == os.getuid() and opened.st_rdev == seen.st_rdev:
                mux_shared.write_all(fd, sequence.encode())
        finally:
            os.close(fd)


class RexStreamAdapter:
    """The lane engine's `rex events` stream (mux_lane.backend_rex.RexStream) as a provider EventStream."""

    def __init__(self, panes: list[str]) -> None:
        from mux_lane.backend_rex import RexStream

        self._stream = RexStream(panes)

    def __enter__(self) -> RexStreamAdapter:
        return self

    def __exit__(self, *_: object) -> None:
        self._stream.close()

    def next(self, timeout: float) -> Event | None:
        event = self._stream.next(timeout)
        if event is None:
            return None
        return Event(event.kind, set(event.panes), event.state)


class RexProvider:
    """mux_provider.Provider over the rex CLI, for one tool's seam."""

    name = "rex"
    label = "Rex"
    place = "window"
    workspace_metavar = "SESSION"
    pane_env = "REX_BLOCK"
    id_keys: tuple[str, ...] = ("block_id", "window_id", "session_id")
    capabilities: frozenset[mux_shared.Capability] = mux_shared.backend_capabilities("rex")

    def __init__(self, tool: str = "mux-job", error: ErrorFactory = ProviderError) -> None:
        self.tool = tool
        self.error = error
        names = mux_shared.SEAMS[tool]["rex"].cli_env if tool in mux_shared.SEAMS else ()
        self.cli_names = names
        hint = f"set {names[0]} to its CLI" if names else "put rex on PATH"
        self.client = client.Client(names, f"rex not found: install Rex, or {hint}", self._raise)

    def _raise(self, message: str, status: int | None) -> Exception:
        failure = self.error(message, None if status is None else str(status))
        failure.status = status  # type: ignore[attr-defined]  # client.block_window reads it
        return failure

    def rex(self, *args: str, timeout: float = client.DEFAULT_TIMEOUT_S, keep_scope: bool = False) -> str:
        return self.client.run(*args, timeout=timeout, keep_scope=keep_scope)

    def rex_json(self, *args: str, keep_scope: bool = False) -> dict[str, Any]:
        return self.client.json(*args, keep_scope=keep_scope)

    def binary(self) -> str:
        return self.client.binary()

    # identity and workspaces ------------------------------------------------------------------------------

    def own_ids(self) -> Ids:
        block = os.environ.get("REX_BLOCK")
        return {"block_id": block} if block else {}

    def own_workspace(self) -> str:
        if not os.environ.get("REX_BLOCK"):
            raise self.error("not in a Rex terminal (REX_BLOCK is unset): pass --workspace SESSION", None)
        try:
            session = self.rex_json("whoami", "--json", keep_scope=True).get("session_id")
        except Exception as error:  # the tool's own error, from the client
            raise self.error(f"cannot tell your Rex session ({error}); pass --workspace SESSION", None) from None
        if not session:
            raise self.error("cannot tell your Rex session (rex whoami names none); pass --workspace SESSION", None)
        return str(session)

    def resolve_workspace(self, target: str) -> str:
        """Rex takes a session's ID or label as it is."""
        return target

    # panes ------------------------------------------------------------------------------------------------

    def open_pane(self, workspace: str, label: str, cwd: Path, argv: list[str], env: Mapping[str, str]) -> Ids:
        flags: list[str] = []
        for key, value in env.items():
            flags += ["--env", f"{key}={value}"]
        created = self.rex_json("window", "new", "-s", workspace, label, "-c", str(cwd), "--focus=false",
                                "--interactive", "--json", *flags, "--", *argv)
        block = str((created.get("block_ids") or [""])[0])
        if not block:
            raise self.error("rex window new returned no block", None)
        return {"session_id": workspace, "block_id": block, "window_id": str(created.get("window_id") or "")}

    def locate(self, ids: Mapping[str, Any], label: str) -> Ids | None:
        """A block keeps its ID wherever it moves: the record's IDs while it is open, None once it is gone."""
        block = ids.get("block_id")
        return dict(ids) if block and self.client.block_open(str(block)) else None

    def pane_alive(self, pane: str) -> bool:
        return self.client.block_open(pane)

    def list_panes(self, workspace: str) -> list[Pane]:
        windows = self.rex_json("window", "ls", "-s", workspace, "--json", "--short=false").get("windows") or []
        rows = []
        for row in windows:
            if not isinstance(row, dict):
                continue
            blocks = [str(item) for item in row.get("block_ids") or [] if item]
            rows.append(Pane(blocks[0] if blocks else None, row.get("label"), str(row.get("window_id") or "") or None,
                             workspace))
        return rows

    def close_pane(self, pane: str) -> None:
        try:
            self.rex("block", "close", pane)
        except Exception as error:
            if getattr(error, "status", None) != client.NOT_FOUND:
                raise

    def describe(self, pane: str) -> tuple[str, str]:
        """(session label, block label), ('', '') when Rex cannot say within DESCRIBE_S."""
        def call(*args: str) -> dict[str, Any]:
            try:
                return client.parse_object(self.rex(f"--timeout={DESCRIBE_S:g}s", *args, timeout=DESCRIBE_S + 1),
                                           lambda: ValueError("not JSON"))
            except Exception:  # noqa: BLE001 - a notice names what it can
                return {}
        info = call("block", "inspect", pane, "--json")
        label = str((info.get("block") or {}).get("label") or "")
        session = str(info.get("session_id") or "")
        name = ""
        if session:
            rows = call("ls", "--json").get("sessions") or []
            name = next((str(row.get("label") or "") for row in rows
                         if isinstance(row, dict) and row.get("session_id") == session), "")
        return name, label

    # input and screen -------------------------------------------------------------------------------------

    def send_text(self, pane: str, text: str) -> None:
        """Paste `text` into the block (`api call block.event`), retried once in the block's current session when
        it moved to another."""
        session = self.rex_json("block", "inspect", pane, "--json").get("session_id")
        payload = {"session_id": session, "block_id": pane, "event": {"type": "paste", "payload": {"text": text}}}
        self.rex("api", "call", "block.event", json.dumps(payload))

    def send_keys(self, pane: str, *keys: str) -> None:
        for key in keys:  # one key per call: rex send-key takes a single key
            self.rex("send-key", "-b", pane, key)

    def capture(self, pane: str, lines: int | None = None) -> str:
        text = self.rex("capture", "-b", pane, "--trim", "--unwrap")
        return "\n".join(text.splitlines()[-lines:]) if lines else text.rstrip("\n")

    # agents and events ------------------------------------------------------------------------------------

    def agent_state(self, pane: str) -> str | None:
        """The state of the block's root program status record (the agent's), None without one."""
        answer = self.rex_json("block", "call", "-b", pane, "program_status")
        root = [row for row in answer.get("records") or [] if isinstance(row, dict) and not row.get("id")]
        if not root:
            return None
        latest = max(root, key=lambda row: str(row.get("updated_at") or ""))
        state = latest.get("state")
        return str(state) if state else None

    def events(self, panes: list[str]) -> EventStream:
        return RexStreamAdapter(panes)

    # outputs ----------------------------------------------------------------------------------------------

    def notify(self, title: str, body: str, *, sound: str = "request", here: bool = False) -> None:
        """Rex has no notification call: OSC 9 on this program's own terminal (`here`: stdout, the body only), else
        on the caller's terminal (remembered before a wait detached: prepare_notify)."""
        if here:
            with contextlib.suppress(OSError):
                sys.stdout.write(mux_shared.osc9(body))
                sys.stdout.flush()
            return
        mux_shared.terminal_notice(f"{title}: {body}")

    def sidebar_status(self, ids: Mapping[str, Any], label: str, source: str, state: str, text: str = "", *,
                       record: str | None = None, badge: str = "",
                       title: str = "") -> None:
        """OSC 7501: the root record on this program's own terminal (stdout), or the child record `record` on the
        caller's block's terminal (outside a Herdr pane nested in it). Rex shows the state itself (no badge) under the
        window's label (no title: `title` is for a provider whose status takes the label's place). The app is
        `source`'s last part (loomatic:mux-job: mux-job)."""
        sequence = program_status(state, text, source.rsplit(":", 1)[-1], record)
        if record is None:
            with contextlib.suppress(OSError):
                sys.stdout.write(sequence)
                sys.stdout.flush()
            return
        if os.environ.get("HERDR_ENV") == "1" or not os.environ.get("REX_BLOCK"):
            return
        write_terminal(sequence)

    def prepare_notify(self) -> None:
        mux_shared.remember_terminal()

    # machines ---------------------------------------------------------------------------------------------

    def list_hosts(self, timeout: float = 30.0) -> HostListing:
        """The saved Rex hosts (`rex hosts --json`, never starting a server; Rex 1.0.1 nests each under "host"). The
        home entry, or a row marked this_machine, is where the list comes from, not a saved host; a host is driven over
        its first usable ssh:// endpoint, else listed with `unusable` saying why. Disabled: `enabled: false` or
        `disabled: true`."""
        binary = client.find_rex(self.cli_names, executable=True)
        if binary is None:
            return HostListing("rex", HOSTS_COMMAND, "missing", "rex not found (PATH, Rex.app)")
        data, failed = host_listing_json([binary, *HOSTS_ARGS], "rex", HOSTS_COMMAND, timeout,
                                         missing_status=SHIM_WITHOUT_APP)
        if failed is not None:
            return failed
        hosts = rex_hosts_of(data)
        if hosts is None:
            return HostListing("rex", HOSTS_COMMAND, "failed", f"{HOSTS_COMMAND} failed: unexpected JSON")
        return HostListing("rex", HOSTS_COMMAND, "listed", None, tuple(hosts))

    # presentation -----------------------------------------------------------------------------------------

    def where(self, label: str, ids: Mapping[str, Any]) -> str:
        return (f"window {label} ({ids.get('window_id')}, block {ids.get('block_id')}, "
                f"session {ids.get('session_id')})")

    def read_hint(self, pane: Pane, workspace: str) -> tuple[str, str]:
        return f"window {pane.window_id}", f"rex capture -w {pane.window_id} -s {workspace}"

    def child_env(self) -> dict[str, str]:
        """The seam's variable naming this rex, for a process the provider starts (its runner calls rex too)."""
        return {self.cli_names[0]: self.binary()} if self.cli_names else {}
