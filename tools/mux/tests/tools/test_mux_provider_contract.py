"""The provider contract suite: one case per primitive and per capability of mux_provider.Provider, parameterized over
the Rex and Herdr providers against their subprocess fakes (tests/fakes/fake_mux_fixtures.py: FAKE_REX, whose `window
new` really runs the window's command, and FAKE_HERDR_PANES, whose tabs really run their typed line).

Each case states what every provider does; where the multiplexers differ by nature (a Rex block keeps its ID, Herdr
reuses pane IDs; Rex shows a program's status, Herdr only display metadata), the case checks each provider's own
documented form. The generic logic that calls these primitives runs in process against the in-memory fake
(test_mux_job_generic.py, test_mux_provider_tools.py).
"""
from __future__ import annotations

import base64
import contextlib
import json
import os
import re
import select
import signal
import socket
import sys
import threading
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import pytest

import fake_rex_hygiene as hygiene
import mux_provider
import mux_shared
from fake_mux_fixtures import FAKE_HERDR_PANES, FAKE_REX, temporary_directory, write_fakes
from mux_shared import Capability

SESSION = "session:01-test"
REX_CALLER = "block:00"
HERDR_CALLER = "w1:p1"
OSC7501 = re.compile(r"\x1b\]7501;([^\x1b\x07]*)(?:\x1b\\|\x07)")
# The pane's program, one line (Herdr types it): says hello with its MARK, reports itself working (OSC 7501, a root
# record), then sleeps.
PROGRAM = ("import os, sys, time; sys.stdout.write('hello ' + os.environ.get('MARK', '') + '\\n'); "
           "sys.stdout.write('\\x1b]7501;state=working:app=fake\\x1b\\\\'); sys.stdout.flush(); time.sleep(60)")


@pytest.fixture(scope="module", autouse=True)
def _hygiene() -> None:
    hygiene.install()


class Harness:
    """One provider over its subprocess fake, in this process's environment (the providers read os.environ)."""

    def __init__(self, name: str, base: Path, monkeypatch: pytest.MonkeyPatch) -> None:
        self.name, self.base = name, base
        self.bin = base / "bin"
        self.state = base / "state.json"
        self.log = base / "calls.jsonl"
        self.log.touch()
        for key in ("REX_BLOCK", "REX_SESSION", "HERDR_PANE_ID", "HERDR_ENV", "HERDR_SOCKET_PATH", "MUX_BACKEND",
                    "MUX_NOTICE_TTY", "MUX_NOTICE_TTY_ANCHOR"):
            monkeypatch.delenv(key, raising=False)
        for key, value in hygiene.env().items():
            monkeypatch.setenv(key, value)
        if name == "rex":
            write_fakes(self.bin, {"rex": FAKE_REX})
            self.state.write_text(json.dumps({
                "session": SESSION, "serial": 0, "windows": [], "pids": [], "dir": str(base), "log": str(self.log),
                "sessions": [{"session_id": SESSION, "label": "work"}],
                "blocks": {REX_CALLER: {"window_id": "window:00", "session": SESSION, "label": "coord"}}}))
            monkeypatch.setenv("FAKE_REX_STATE", str(self.state))
            monkeypatch.setenv("REX_BLOCK", REX_CALLER)
            monkeypatch.setenv("MUX_JOB_REX", str(self.bin / "rex"))
            monkeypatch.setenv("LANE_REX", str(self.bin / "rex"))  # the lane engine's stream, behind events()
            monkeypatch.setenv("FAKE_REX_HOSTS", json.dumps([
                {"id": "host:1", "label": "box2", "endpoints": ["ssh://me@box2.lan"]},
                {"id": "host:2", "label": "web", "endpoints": ["https://web"]}]))
        else:
            write_fakes(self.bin, {"herdr": FAKE_HERDR_PANES})
            caller = {"tab_id": "w1:t1", "workspace_id": "w1", "label": "coord", "pid": 0}
            self.state.write_text(json.dumps({
                "workspaces": [{"workspace_id": "w1", "label": "work"}, {"workspace_id": "w2", "label": "other"}],
                "panes": {HERDR_CALLER: caller}, "serial": 1, "pids": [], "dir": str(base), "log": str(self.log),
                "machines": [{"id": "m1", "label": "box2", "target": "me@box2.lan", "enabled": True},
                             {"id": "m2", "label": "bad", "target": "-oProxy=x", "enabled": False},
                             {"id": "m3", "label": "local"}]}))
            monkeypatch.setenv("FAKE_HERDR_STATE", str(self.state))
            monkeypatch.setenv("HERDR_PANE_ID", HERDR_CALLER)
            monkeypatch.setenv("MUX_JOB_HERDR", str(self.bin / "herdr"))
        monkeypatch.setenv("PATH", f"{self.bin}{os.pathsep}{os.environ.get('PATH', '')}")
        self.provider = mux_provider.provider(name, "mux-job")
        self.caller = REX_CALLER if name == "rex" else HERDR_CALLER
        self.workspace = SESSION if name == "rex" else "w1"

    def load(self) -> dict[str, Any]:
        return json.loads(self.state.read_text())

    def edit(self, change: Callable[[dict[str, Any]], None]) -> None:
        data = self.load()
        change(data)
        self.state.write_text(json.dumps(data))

    def calls(self) -> list[list[str]]:
        rows = [json.loads(line) for line in self.log.read_text().splitlines() if line.strip()]
        return [[word for word in row if word != "--autostart=false"] for row in rows]

    def open(self, label: str = "job-probe", mark: str = "m1") -> dict[str, Any]:
        return self.provider.open_pane(self.workspace, label, self.base, [sys.executable, "-c", PROGRAM],
                                       {"MARK": mark})

    def pane_of(self, ids: dict[str, Any]) -> str:
        return str(ids[self.provider.id_keys[0]])

    def output(self, pane: str) -> str:
        row = (self.load()["blocks"] if self.name == "rex" else self.load()["panes"]).get(pane) or {}
        path = row.get("out")
        return Path(path).read_text(errors="replace") if path and Path(path).exists() else ""

    def input(self, pane: str) -> str:
        row = (self.load()["blocks"] if self.name == "rex" else self.load()["panes"]).get(pane) or {}
        path = row.get("in")
        return Path(path).read_text() if path and Path(path).exists() else ""

    def wait_for(self, condition: Callable[[], object], what: str, seconds: float = 20) -> None:
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            if condition():
                return
            time.sleep(0.05)
        raise AssertionError(f"timed out waiting for {what}")

    def cleanup(self) -> None:
        for pid in self.load().get("pids", []):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pid, signal.SIGKILL)


@pytest.fixture(params=mux_shared.BACKEND_NAMES)
def harness(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    with temporary_directory(f"prov-{request.param}-", dir="/tmp" if Path("/tmp").is_dir() else None) as base:
        built = Harness(request.param, Path(base), monkeypatch)
        try:
            yield built
        finally:
            built.cleanup()


# capabilities ------------------------------------------------------------------------------------------------

@pytest.mark.parametrize("name", mux_shared.BACKEND_NAMES)
@pytest.mark.parametrize("capability", list(Capability), ids=lambda capability: capability.flag)
def test_each_capability_is_declared_and_a_missing_one_exits_69_naming_the_gap(
        name: str, capability: Capability, capsys: pytest.CaptureFixture[str]) -> None:
    provider = mux_provider.provider(name)
    assert provider.capabilities == mux_shared.CAPABILITIES[name]
    assert mux_provider.has(provider, capability) is (capability in mux_shared.CAPABILITIES[name])
    if mux_provider.has(provider, capability):
        mux_provider.require(provider, capability, "mux-test sub", prog="mux-test")
        assert capsys.readouterr().err == ""
        return
    with pytest.raises(SystemExit) as refused:
        mux_provider.require(provider, capability, "mux-test sub", prog="mux-test")
    assert refused.value.code == mux_provider.EX_UNAVAILABLE == 69
    err = capsys.readouterr().err
    assert f"lacks capability {capability.flag}" in err and mux_shared.BACKEND_LABELS[name] in err
    assert "nothing was changed (not a lane result)" in err


@pytest.mark.parametrize("name", mux_shared.BACKEND_NAMES)
def test_the_named_providers_are_the_backends_and_an_unknown_one_is_refused(name: str) -> None:
    provider = mux_provider.provider(name)
    assert (provider.name, provider.label) == (name, mux_shared.BACKEND_LABELS[name])
    with pytest.raises(KeyError):
        mux_provider.provider("tmux")


def test_mux_backend_and_its_variable_select_the_provider(tmp_path: Path) -> None:
    config = tmp_path / "mux/config.toml"
    config.parent.mkdir()
    config.write_text('backend = "herdr"\n')
    env = {"XDG_CONFIG_HOME": str(tmp_path), "HOME": str(tmp_path)}
    assert mux_provider.select(env) == "herdr"
    assert mux_provider.select({**env, "MUX_BACKEND": "rex"}) == "rex"
    assert mux_provider.select({"HOME": str(tmp_path / "none")}) is None
    with pytest.raises(ValueError, match="MUX_BACKEND='tmux'"):
        mux_provider.select({**env, "MUX_BACKEND": "tmux"})


# identity and workspaces -------------------------------------------------------------------------------------

def test_own_ids_name_this_process_terminal(harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    ids = harness.provider.own_ids()
    assert ids[harness.provider.id_keys[0]] == harness.caller
    monkeypatch.delenv(harness.provider.pane_env)
    assert harness.provider.own_ids() == {}


def test_own_workspace_is_the_callers_and_outside_a_terminal_needs_workspace(
        harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    assert harness.provider.own_workspace() == harness.workspace
    monkeypatch.delenv(harness.provider.pane_env)
    with pytest.raises(mux_provider.ProviderError, match="pass --workspace"):
        harness.provider.own_workspace()


def test_resolve_workspace_takes_an_id_or_a_label(harness: Harness) -> None:
    assert harness.provider.resolve_workspace(harness.workspace) == harness.workspace
    if harness.name == "rex":  # rex takes a session's ID or label as it is
        assert harness.provider.resolve_workspace("work") == "work"
        return
    assert harness.provider.resolve_workspace("other") == "w2"
    with pytest.raises(mux_provider.ProviderError, match="no Herdr workspace 'nope'"):
        harness.provider.resolve_workspace("nope")


# panes -------------------------------------------------------------------------------------------------------

def test_open_pane_runs_the_command_with_its_env_in_a_labeled_unfocused_pane(harness: Harness) -> None:
    ids = harness.open(mark="opened")
    pane = harness.pane_of(ids)
    assert set(harness.provider.id_keys) <= set(ids)
    harness.wait_for(lambda: "hello opened" in harness.output(pane), "the program's output")
    assert any(row.label == "job-probe" for row in harness.provider.list_panes(harness.workspace))
    opened = [row for row in harness.calls() if row[:2] in (["window", "new"], ["tab", "create"])]
    assert opened and ("--focus=false" in opened[0] or "--no-focus" in opened[0])


def test_locate_finds_an_open_pane_and_none_once_it_is_gone(harness: Harness) -> None:
    ids = harness.open()
    found = harness.provider.locate(ids, "job-probe")
    assert found is not None and harness.pane_of(found) == harness.pane_of(ids)
    harness.provider.close_pane(harness.pane_of(ids))
    assert harness.provider.locate(ids, "job-probe") is None


def test_pane_alive_is_true_for_an_open_pane_and_false_once_closed(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    assert harness.provider.pane_alive(pane) is True
    harness.provider.close_pane(pane)
    assert harness.provider.pane_alive(pane) is False


def test_list_panes_lists_the_opened_panes_with_their_labels(harness: Harness) -> None:
    harness.open("job-one")
    harness.open("job-two")
    labels = [row.label for row in harness.provider.list_panes(harness.workspace)]
    assert "job-one" in labels and "job-two" in labels


def test_close_pane_closes_it_and_a_gone_pane_is_no_error(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    harness.provider.close_pane(pane)
    assert not harness.provider.pane_alive(pane)
    harness.provider.close_pane(pane)  # already gone: no error


def test_describe_names_the_workspace_and_the_pane(harness: Harness) -> None:
    assert harness.provider.describe(harness.caller) == ("work", "coord")
    assert harness.provider.describe("block:99" if harness.name == "rex" else "w9:p9") == ("", "")


# input and screen ----------------------------------------------------------------------------------------------

def test_send_text_reaches_the_pane(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    harness.provider.send_text(pane, "typed words")
    assert harness.input(pane) == "typed words"


def test_send_keys_reaches_the_pane_one_key_after_another(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    harness.provider.send_keys(pane, "down", "enter")
    assert harness.input(pane) == "KEY:down\n\n"


def test_capture_reads_the_panes_output(harness: Harness) -> None:
    pane = harness.pane_of(harness.open(mark="screen"))
    harness.wait_for(lambda: "hello screen" in harness.output(pane), "the program's output")
    assert "hello screen" in harness.provider.capture(pane)


# agents and events --------------------------------------------------------------------------------------------

def set_agent(harness: Harness, pane: str, state: str) -> None:
    """The agent's state: on Rex the program's own report (PROGRAM prints one), on Herdr the server's."""
    if harness.name == "rex":
        harness.wait_for(lambda: "7501" in harness.output(pane), "the program's status report")
    else:
        harness.edit(lambda data: data["panes"][pane].update(agent=state))


def test_agent_state_is_the_agents_reported_state(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    set_agent(harness, pane, "working")
    assert harness.provider.agent_state(pane) == "working"
    harness.provider.close_pane(pane)
    if harness.name == "herdr":  # no agent there: no state
        assert harness.provider.agent_state(pane) is None
    else:  # the block is gone: Rex says so
        with pytest.raises(mux_provider.ProviderError):
            harness.provider.agent_state(pane)


class EventServer:
    """A Herdr event bus: accepts subscriptions and pushes events (as herdr_events reads them)."""

    def __init__(self, path: Path) -> None:
        self.clients: list[socket.socket] = []
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(path))
        self.server.listen()
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self) -> None:
        while True:
            try:
                conn, _ = self.server.accept()
            except OSError:
                return
            buffer = b""
            while b"\n" not in buffer:
                chunk = conn.recv(65536)
                if not chunk:
                    break
                buffer += chunk
            request = json.loads(buffer.split(b"\n")[0] or b"{}")
            conn.sendall((json.dumps({"id": request.get("id"), "result": {"type": "subscription_started"}})
                          + "\n").encode())
            self.clients.append(conn)

    def emit(self, event: str, **data: object) -> None:
        for conn in self.clients:
            conn.sendall((json.dumps({"event": event, "data": data}) + "\n").encode())

    def close(self) -> None:
        for conn in self.clients:
            conn.close()
        self.server.close()


def test_events_stream_an_agents_state_change(harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    if harness.name == "rex":
        ids = harness.provider.open_pane(harness.workspace, "job-late", harness.base, [
            sys.executable, "-c", "import time, sys; time.sleep(1.5); "
            "sys.stdout.write('\\x1b]7501;state=working:app=fake\\x1b\\\\'); sys.stdout.flush(); time.sleep(60)"], {})
        pane = harness.pane_of(ids)
        with harness.provider.events([pane]) as stream:
            deadline = time.monotonic() + 20
            event = None
            while time.monotonic() < deadline and (event is None or event.kind != "state"):
                event = stream.next(1)
        assert event is not None and (event.kind, event.panes, event.state) == ("state", {pane}, "working")
        return
    path = harness.base / "h.sock"
    server = EventServer(path)
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(path))
    try:
        with harness.provider.events(["w1:p5"]) as stream:
            deadline = time.monotonic() + 10
            while not server.clients and time.monotonic() < deadline:
                time.sleep(0.02)
            server.emit("pane_agent_status_changed", pane_id="w1:p5", agent_status="blocked")
            event = stream.next(5)
        assert event is not None and (event.kind, event.panes, event.state) == ("state", {"w1:p5"}, "blocked")
    finally:
        server.close()


# outputs ------------------------------------------------------------------------------------------------------

def test_notify_reaches_the_user(harness: Harness, capfd: pytest.CaptureFixture[str],
                                 monkeypatch: pytest.MonkeyPatch) -> None:
    if harness.name == "rex":  # no notification call: OSC 9, on its own terminal (here) or the caller's
        harness.provider.notify("Job x done", "x: finished", sound="done", here=True)
        assert capfd.readouterr().out == "\x1b]9;x: finished\x07"
        master, slave = os.openpty()
        try:
            monkeypatch.setenv("MUX_NOTICE_TTY", os.ttyname(slave))
            harness.provider.notify("mux-job wait", "first\nlast", sound="request")
            assert select.select([master], [], [], 5)[0]
            assert os.read(master, 4096) == b"\x1b]9;mux-job wait: first last\x07"
        finally:
            os.close(master)
            os.close(slave)
        return
    harness.provider.notify("Job x done", "x: finished", sound="done", here=True)
    harness.provider.notify("mux-job wait", "first\nmiddle\nlast", sound="request")
    assert harness.load()["notices"] == [["Job x done", "x: finished", "done"],
                                         ["mux-job wait", "first … last", "request"]]


def test_sidebar_status_shows_a_programs_state_beside_its_pane(harness: Harness,
                                                               capfd: pytest.CaptureFixture[str]) -> None:
    if harness.name == "rex":  # program status: OSC 7501 on the program's own terminal
        harness.provider.sidebar_status({}, "job-x", "loomatic:mux-job", "working", "x: sh running",
                                        title="job-x: sh running")
        harness.provider.sidebar_status({}, "job-x", "loomatic:mux-job", "clear")
        out = capfd.readouterr().out
        records = [dict(pair.split("=", 1) for pair in body.split(":")) for body in OSC7501.findall(out)]
        assert [(row["state"], row.get("app")) for row in records] == [("working", "mux-job"), ("clear", None)]
        assert base64.b64decode(records[0]["msg"]).decode() == "x: sh running"
        return
    ids = harness.open("job-x")
    harness.provider.sidebar_status(ids, "job-x", "loomatic:mux-job", "working", "x: sh running",
                                    title="job-x: sh running")
    harness.provider.sidebar_status({"pane_id": HERDR_CALLER}, "", "lane-heavy", "working", "queued",
                                    record="lane-heavy-1", badge="heavy: queued")
    harness.provider.sidebar_status({"pane_id": HERDR_CALLER}, "", "lane-heavy", "clear", record="lane-heavy-1")
    pane = harness.pane_of(ids)
    assert harness.load()["metadata"] == [
        [pane, "--source", "loomatic:mux-job", "--title", "job-x: sh running"],
        [HERDR_CALLER, "--source", "lane-heavy", "--title", "queued", "--state-label", "working=heavy: queued"],
        [HERDR_CALLER, "--source", "lane-heavy", "--clear-title", "--clear-state-labels"]]


# machines -----------------------------------------------------------------------------------------------------

def test_list_hosts_lists_the_saved_machines_as_host_records(harness: Harness) -> None:
    listing = harness.provider.list_hosts(timeout=10)
    assert (listing.backend, listing.status, listing.error) == (harness.name, "listed", None)
    rows = [(host.name, host.id, host.enabled, host.ssh_target, host.unusable) for host in listing.hosts]
    if harness.name == "rex":
        assert listing.command == "rex hosts"
        assert rows == [("box2", "host:1", True, "me@box2.lan", None),
                        ("web", "host:2", True, None, "no ssh:// endpoint to drive it over SSH (endpoints: "
                                                         "https://web)")]
    else:
        assert listing.command == "herdr machine list"
        assert rows == [("box2", "m1", True, "me@box2.lan", None),
                        ("bad", "m2", False, None, "its SSH target is not usable")]
    assert all(host.backend == harness.name for host in listing.hosts)
