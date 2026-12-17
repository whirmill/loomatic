"""The provider contract suite: one case per primitive and per capability of mux_provider.Provider, parameterized over
the Rex and Herdr providers against their subprocess fakes (tests/fakes/fake_mux_fixtures.py: FAKE_REX, whose `window
new` really runs the window's command, and FAKE_HERDR_PANES, whose tabs really run their typed line).

Each case states what every provider does; where the multiplexers differ by nature (a Rex block keeps its ID, Herdr
reuses pane IDs; Rex shows a program's status, Herdr only display metadata), the case checks each provider's own
documented form. The cases of the contract every provider keeps alike (mux_provider.Provider's docstring: errors, a
gone pane, workspaces, what list_panes lists) run over the in-memory fake too (`every`: FakeProvider, which the
generic suites, test_mux_job_generic.py and test_mux_provider_tools.py, run against in process), so it cannot drift
from the real providers. The lane provider's block (mux_provider.LaneProvider: the lane engine's RexBackend and
HerdrBackend over the same fakes, and the fake) covers what the three keep alike: own_pane, open_lane, panes,
close_lane, look, named_agent, events_unavailable and check_events, and a stream's wake_on; the agent primitives that
need a running harness (start_agent, submit, wait_state) stay with the lane suites (tests/lane).

Then the layout commands over each provider's adapter (RexLayout, HerdrLayout on fakes/fake_layouts.py) and
mux-layout end to end, and the typed interfaces (the LaneBackend Protocol, structurally and through basedpyright),
the capability table against docs/mux.md and the seams: the cases of the retired test_mux_conformance_* suites (#211).
"""
from __future__ import annotations

import base64
import contextlib
import json
import os
import re
import select
import shlex
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import pytest

import importlib.machinery
import importlib.util
import inspect
import io
import shutil
from contextlib import redirect_stderr, redirect_stdout
from typing import Generic, Protocol

import check_lane_types
import gate_python
from mux_dispatch import core as dispatch_core
from mux_herdr import job as herdr_job
from mux_lane import backend as lane_backend
from mux_lane.backend import EventStream, LaneBackend
from mux_lane.backend_herdr import HerdrBackend, HerdrStream
from mux_lane.backend_rex import RexStream
from mux_rex import job as rex_job
from mux_rex import layout as rex_layout
from mux_rex import service as rex_service
from mux_shared import (BACKEND_LABELS, CAPABILITIES, EX_UNAVAILABLE, SEAMS, SELECT_ENV, backend_capabilities,
                        capability_gap, has_capability, require_capability, seam)
import fake_rex_hygiene as hygiene
import mux_provider
import mux_shared
from fake_layouts import DESKTOP, FAKE_REX as FAKE_REX_LAYOUT_BODY, FakeHerdr, LayoutDriver, _assert_trees_equal, _HerdrSocketServer, herdr_layout
from fake_mux_fixtures import FAKE_HERDR_PANES, FAKE_REX, temporary_directory, write_fakes
from fake_provider import FakeProvider
import mux_layout_plan
from gate_python import system_path
from mux_layout_plan import Split, chain, leaves, plan
from mux_shared import BACKEND_NAMES, Capability, seam_env

SESSION = "session:01-test"
OTHER_SESSION = "session:02-other"
REX_CALLER = "block:00"
HERDR_CALLER = "w1:p1"
EVENTS_UNAVAILABLE = "events_unavailable"  # mux_provider.EVENTS_UNAVAILABLE: an event stream's failure code
LAYOUT_LAUNCHER = Path(__file__).resolve().parents[2] / "bin/mux-layout"
HERDR_BIN = Path(__file__).resolve().parents[2] / "bin"
OSC7501 = re.compile(r"\x1b\]7501;([^\x1b\x07]*)(?:\x1b\\|\x07)")
# The pane's program, one line (Herdr types it): says hello with its MARK, reports itself working (OSC 7501, a root
# record), then sleeps.
PROGRAM = ("import os, sys, time; sys.stdout.write('hello ' + os.environ.get('MARK', '') + '\\n'); "
           "sys.stdout.write('\\x1b]7501;state=working:app=fake\\x1b\\\\'); sys.stdout.flush(); time.sleep(60)")


@pytest.fixture(scope="module", autouse=True)
def _hygiene() -> None:
    hygiene.install()


class Harness:
    """One provider over its subprocess fake, in this process's environment (the providers read os.environ); "fake":
    the in-memory FakeProvider (its panes run nothing)."""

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
                "sessions": [{"session_id": SESSION, "label": "work"}, {"session_id": OTHER_SESSION, "label": "other"}],
                "blocks": {REX_CALLER: {"window_id": "window:00", "session": SESSION, "label": "coord"}}}))
            monkeypatch.setenv("FAKE_REX_STATE", str(self.state))
            monkeypatch.setenv("REX_BLOCK", REX_CALLER)
            monkeypatch.setenv("MUX_JOB_REX", str(self.bin / "rex"))  # the seam's rex: events() runs it too
            monkeypatch.setenv("FAKE_REX_HOSTS", json.dumps([
                {"id": "host:1", "label": "box2", "endpoints": ["ssh://me@box2.lan"]},
                {"id": "host:2", "label": "web", "endpoints": ["https://web"]}]))
        elif name == "herdr":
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
        self.provider: mux_provider.Provider
        if name == "fake":
            fake = FakeProvider(workspaces={"w1": "work", "w2": "other"})
            fake.own = fake.add_pane("coord", "w1")
            self.provider = fake
        else:
            self.provider = mux_provider.provider(name, "mux-job")
        self.caller = {"rex": REX_CALLER, "herdr": HERDR_CALLER}.get(name, "w1:p1")
        self.workspace = SESSION if name == "rex" else "w1"
        self.other_workspace = OTHER_SESSION if name == "rex" else "w2"
        self.gone = {"rex": "block:99", "herdr": "w9:p9"}.get(name, "w9:p9")

    def load(self) -> dict[str, Any]:
        return json.loads(self.state.read_text())

    def edit(self, change: Callable[[dict[str, Any]], None]) -> None:
        data = self.load()
        change(data)
        self.state.write_text(json.dumps(data))

    def calls(self) -> list[list[str]]:
        rows = [json.loads(line) for line in self.log.read_text().splitlines() if line.strip()]
        return [[word for word in row if word != "--autostart=false"] for row in rows]

    def open(self, label: str = "job-probe", mark: str = "m1", workspace: str | None = None,
             program: str = PROGRAM) -> dict[str, Any]:
        return self.provider.open_pane(workspace or self.workspace, label, self.base, [sys.executable, "-c", program],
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
        if self.name == "fake":
            return
        for pid in self.load().get("pids", []):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.killpg(pid, signal.SIGKILL)


@contextlib.contextmanager
def built(name: str, monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    with temporary_directory(f"prov-{name}-", dir="/tmp" if Path("/tmp").is_dir() else None) as base:
        made = Harness(name, Path(base), monkeypatch)
        try:
            yield made
        finally:
            made.cleanup()


@pytest.fixture(params=mux_shared.BACKEND_NAMES)
def harness(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    with built(request.param, monkeypatch) as made:
        yield made


@pytest.fixture(params=(*mux_shared.BACKEND_NAMES, "fake"))
def every(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    """A harness over each real provider and the in-memory fake: the contract cases they keep alike."""
    with built(request.param, monkeypatch) as made:
        yield made


@pytest.fixture
def herdr(monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    """The Herdr provider alone, for what only a Herdr pane has (a reused pane ID, a shell PID as its identity)."""
    with built("herdr", monkeypatch) as made:
        yield made


@pytest.fixture
def rex(monkeypatch: pytest.MonkeyPatch) -> Iterator[Harness]:
    """The Rex provider alone, for what only a Rex block has (a session it moves between, a child status record)."""
    with built("rex", monkeypatch) as made:
        yield made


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


def test_resolve_workspace_takes_an_id_or_a_label_and_refuses_an_unknown_one(every: Harness) -> None:
    assert every.provider.resolve_workspace(every.workspace) == every.workspace
    assert every.provider.resolve_workspace("other") == every.other_workspace  # a label: its ID
    with pytest.raises(mux_provider.ProviderError, match=r"no \w+ (session|workspace) 'nope' \(an ID or a label: "):
        every.provider.resolve_workspace("nope")


def test_pick_workspace_refuses_a_label_several_workspaces_share() -> None:
    rows = [{"id": "a", "label": "dup"}, {"id": "b", "label": "dup"}, {"id": "dup2", "label": "x"}]
    assert mux_provider.pick_workspace(rows, "b", "id", "Rex session", "rex ls") == "b"
    with pytest.raises(mux_provider.ProviderError, match=r"'dup' labels more than one Rex session \(a, b\): pass"):
        mux_provider.pick_workspace(rows, "dup", "id", "Rex session", "rex ls")


# panes -------------------------------------------------------------------------------------------------------

def test_open_pane_runs_the_command_with_its_env_in_a_labeled_unfocused_pane(harness: Harness) -> None:
    ids = harness.open(mark="opened")
    pane = harness.pane_of(ids)
    assert set(harness.provider.id_keys) <= set(ids)
    harness.wait_for(lambda: "hello opened" in harness.output(pane), "the program's output")
    assert any(row.label == "job-probe" for row in harness.provider.list_panes(harness.workspace))
    opened = [row for row in harness.calls() if row[:2] in (["window", "new"], ["tab", "create"])]
    assert opened and ("--focus=false" in opened[0] or "--no-focus" in opened[0])


def test_open_pane_is_each_providers_own_window_or_tab(harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """Rex: one `window new` in the session, its environment as --env flags and the argv after --, every call with
    --autostart=false (a provider never starts a server). Herdr: `tab create` (no focus), its pane renamed to the label,
    and the argv typed into its shell as one `exec env K=V ... argv` line; the shell's PID is the pane's identity."""
    raw_log = harness.base / "raw.jsonl"
    monkeypatch.setenv("FAKE_REX_RAW_LOG", str(raw_log))
    ids = harness.open(mark="formed")
    pane = harness.pane_of(ids)
    argv = [sys.executable, "-c", PROGRAM]
    if harness.name == "rex":
        [new] = [row for row in harness.calls() if row[:2] == ["window", "new"]]
        assert new == ["window", "new", "-s", SESSION, "job-probe", "-c", str(harness.base), "--focus=false",
                       "--interactive", "--json", "--env", "MARK=formed", "--", *argv]
        assert (ids["session_id"], ids["block_id"]) == (SESSION, pane) and ids["window_id"]
        raw = [json.loads(line) for line in raw_log.read_text().splitlines() if line.strip()]
        assert raw and all(row[0] == "--autostart=false" for row in raw), raw
        return
    calls = harness.calls()
    assert [row for row in calls if row[:2] == ["tab", "create"]] == [
        ["tab", "create", "--workspace", "w1", "--label", "job-probe", "--cwd", str(harness.base), "--no-focus"]]
    assert ["pane", "rename", pane, "job-probe"] in calls
    [typed] = [row[3] for row in calls if row[:2] == ["pane", "run"]]
    assert shlex.split(typed) == ["exec", "env", "MARK=formed", *argv]
    assert ids["pane_pid"] == harness.load()["panes"][pane]["pid"]
    assert (ids["workspace_id"], ids["tab_id"]) == ("w1", harness.load()["panes"][pane]["tab_id"])


def test_open_workspace_is_each_providers_own_session_or_workspace(harness: Harness) -> None:
    """Rex: one `rex new` whose first window is the pane's (no idle shell window, no --keep-open: the runner keeps
    the window by exec'ing a login shell). Herdr: `workspace create` (no focus), the pane's tab, then the workspace's
    idle shell pane closed."""
    argv = [sys.executable, "-c", PROGRAM]
    ids = harness.provider.open_workspace("services", "svc-probe", harness.base, argv, {"MARK": "spaced"})
    calls = harness.calls()
    if harness.name == "rex":
        assert [row for row in calls if row[:1] == ["new"]] == [
            ["new", "services", "--window", "svc-probe", "-c", str(harness.base), "--interactive", "--json", "--env",
             "MARK=spaced", "--", *argv]]
        assert [row for row in calls if row[:2] == ["window", "new"]] == []
        return
    [made] = [row for row in calls if row[:2] == ["workspace", "create"]]
    assert made == ["workspace", "create", "--label", "services", "--cwd", str(harness.base), "--no-focus"]
    workspace = ids["workspace_id"]
    created = [row for row in calls if row[:2] == ["tab", "create"]]
    assert created and created[0][:4] == ["tab", "create", "--workspace", workspace]
    closed = [row[2] for row in calls if row[:2] == ["pane", "close"]]
    assert len(closed) == 1 and closed[0] != harness.pane_of(ids)  # the idle shell, not the pane


@pytest.mark.parametrize("refusal", ["refuse_run", "no_pid"])
def test_a_herdr_pane_that_cannot_run_its_command_is_closed_and_refused(herdr: Harness, refusal: str) -> None:
    """A `pane run` Herdr refuses, or a pane whose shell Herdr cannot name (no shell PID: nothing could ever prove the
    tab is the program's to close): the new tab is closed and the open fails with Herdr's code."""
    herdr.edit(lambda state: state.update({refusal: True}))
    with pytest.raises(mux_provider.ProviderError) as refused:
        herdr.open()
    assert ("command_too_long" if refusal == "refuse_run" else "names no shell for w1:p3") in str(refused.value)
    assert [row for row in herdr.calls() if row[:2] == ["pane", "close"]] == [["pane", "close", "w1:p3"]]
    assert "w1:p3" not in herdr.load()["panes"]


def test_a_moved_herdr_pane_is_found_by_its_label_and_shell_and_a_reused_id_is_not_the_programs(herdr: Harness) -> None:
    """Herdr reuses pane IDs and herdr-layout moves a pane to a new ID: a pane is the program's only with its label
    and its shell's PID. A moved one is found where it is (its new IDs), also through its former ID that Herdr 0.9.5
    still answers; a pane with the label and another shell, or the ID with another label or shell, is not it. A
    sidebar status follows the moved pane."""
    ids = herdr.open()
    pane, shell = herdr.pane_of(ids), ids["pane_pid"]

    def move(new: str, tab: str, workspace: str = "w1", alias: bool = False) -> None:
        def change(state: dict[str, Any]) -> None:
            old = next(key for key, row in state["panes"].items() if row.get("pid") == shell)
            state["panes"][new] = {**state["panes"].pop(old), "tab_id": tab, "workspace_id": workspace}
            if alias:
                state["aliases"] = {pane: new}
        herdr.edit(change)

    move("w1:p9", "w1:t9")
    assert herdr.provider.locate(ids, "job-probe") == {**ids, "pane_id": "w1:p9", "tab_id": "w1:t9",
                                                       "workspace_id": "w1"}
    herdr.provider.sidebar_status(ids, "job-probe", "loomatic:mux-job", "working", "x: sh running")
    assert herdr.load()["metadata"][-1][:2] == ["w1:p9", "--source"]
    herdr.edit(lambda state: state["panes"].update({"w1:p10": {**state["panes"]["w1:p9"], "pid": 1}}))
    assert herdr.pane_of(herdr.provider.locate(ids, "job-probe")) == "w1:p9"  # the label alone is not it
    herdr.edit(lambda state: state["panes"].pop("w1:p10"))
    move("w2:p1", "w2:t1", "w2", alias=True)
    found = herdr.provider.locate(ids, "job-probe")
    assert found is not None and (found["pane_id"], found["tab_id"], found["workspace_id"]) == ("w2:p1", "w2:t1", "w2")
    herdr.edit(lambda state: state.pop("aliases"))
    # The recorded ID now another pane's: another label, or the label with another shell (each from the pane as it
    # was, so the second keeps the label and changes only the shell).
    original = herdr.load()["panes"]["w2:p1"]
    herdr.edit(lambda state: state["panes"].pop("w2:p1"))
    for change in ({"label": "user-editor"}, {"pid": 1}):
        herdr.edit(lambda state, change=change: state["panes"].update(
            {pane: {**original, **change, "workspace_id": "w1", "tab_id": "w1:t2"}}))
        assert herdr.provider.locate(ids, "job-probe") is None


def test_a_reused_pane_id_is_a_new_instance(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """(server_id, pane ID, pane_instance) names one pane for its whole life: the instance is the same on every ask
    while the pane lives, another pane's differs, a gone pane has none, and a pane later given the same ID is a new
    instance. Herdr reuses pane IDs: another shell under the old ID is another instance, while a pane herdr-layout
    moves keeps its shell and so its instance. A Rex block's ID is never given out again: once the block closes,
    nothing holds it. The fake gives an ID out again with reuse, and keeps the instance across move."""
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(every.base / "herdr.sock"))
    provider = every.provider
    for member in ("server_id", "pane_instance"):
        assert callable(getattr(provider, member, None)), f"the {every.name} provider has no {member}"
    server = provider.server_id()
    assert isinstance(server, str) and server and provider.server_id() == server
    pane = every.pane_of(every.open())
    first = provider.pane_instance(pane)
    assert first is not None and provider.pane_instance(pane) == first
    other = every.pane_of(every.open("job-other", mark="m2"))
    second = provider.pane_instance(other)
    assert second is not None and second != first
    assert provider.pane_instance(every.gone) is None
    if every.name == "rex":
        provider.close_pane(pane)
        assert provider.pane_instance(pane) is None
        assert provider.pane_instance(other) == second
        return
    if every.name == "herdr":
        every.edit(lambda state: state["panes"].__setitem__("w1:p9", state["panes"].pop(pane)))  # moved
        assert provider.pane_instance("w1:p9") == first and provider.pane_instance(pane) is None
        every.edit(lambda state: state["panes"].__setitem__(pane, state["panes"].pop(other)))  # its ID reused
    else:
        assert isinstance(provider, FakeProvider)
        moved = provider.move(pane)
        assert provider.pane_instance(moved) == first and provider.pane_instance(pane) is None
        provider.reuse(pane, "job-probe", every.workspace)
    assert provider.pane_instance(pane) not in (None, first)


def test_server_id_names_the_server_and_refuses_when_it_cannot_tell(
        harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """Rex: the server's host_id (`rex whoami --json`), its instance_id when it reports no host_id. Herdr: the
    session's socket path (HERDR_SOCKET_PATH, resolved); the provider's error without one."""
    assert callable(getattr(harness.provider, "server_id", None)), f"the {harness.name} provider has no server_id"
    if harness.name == "rex":
        assert harness.provider.server_id() == "host_id:fake-host-1"
        harness.edit(lambda state: state.update(no_host_id=True, instance_id="run-2"))
        assert harness.provider.server_id() == "instance_id:run-2"
        harness.edit(lambda state: state.update(instance_id=""))
        with pytest.raises(mux_provider.ProviderError, match="names no host_id or instance_id"):
            harness.provider.server_id()
        return
    (harness.base / "link").symlink_to(harness.base, target_is_directory=True)
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(harness.base / "link" / "herdr.sock"))
    assert harness.provider.server_id() == str((harness.base / "herdr.sock").resolve())
    monkeypatch.delenv("HERDR_SOCKET_PATH")
    monkeypatch.setenv("HOME", str(harness.base))  # no default socket there
    with pytest.raises(mux_provider.ProviderError, match="no session socket"):
        harness.provider.server_id()


def test_the_herdr_server_is_the_default_or_pinned_session_without_the_event_module(
        monkeypatch: pytest.MonkeyPatch, tmp_path: Path) -> None:
    """Without herdr_events the Herdr server is still HERDR_SOCKET_PATH, else the default socket under HOME; a lane
    pinned to a session is that session's socket (`herdr session list`), and the error names what is missing."""
    import mux_herdr.provider as herdr_provider
    import mux_lane.backend_herdr as lane_herdr
    from mux_lane.errors import LaneError

    monkeypatch.setattr(herdr_provider, "herdr_events", None, raising=False)
    monkeypatch.setattr(lane_herdr, "EVENTS", None)
    monkeypatch.delenv("HERDR_SOCKET_PATH", raising=False)
    monkeypatch.setenv("HOME", str(tmp_path))
    provider = mux_provider.provider("herdr", "mux-job")
    with pytest.raises(mux_provider.ProviderError, match=r"no ~/\.config/herdr/herdr\.sock"):
        provider.server_id()
    default = tmp_path / ".config/herdr/herdr.sock"
    default.parent.mkdir(parents=True)
    default.touch()
    assert provider.server_id() == str(default.resolve())
    sockets = {"work": tmp_path / "work.sock"}
    monkeypatch.setattr(lane_herdr, "_SESSION_SOCKETS", {})
    monkeypatch.setattr(lane_herdr, "session_socket", sockets.get)
    backend = lane_herdr.HerdrBackend()
    with lane_herdr.pinned_herdr("work"):
        assert backend.server_id() == str(sockets["work"].resolve())
    with lane_herdr.pinned_herdr("gone"), pytest.raises(LaneError, match="pinned Herdr session 'gone' has no socket"):
        backend.server_id()
    assert backend.server_id() == str(default.resolve())


def test_a_pane_in_another_workspace_than_the_callers_is_alive_read_and_closed(every: Harness) -> None:
    """On Rex the caller's REX_BLOCK scopes a call to its session: the provider names the other block explicitly."""
    pane = every.pane_of(every.open("job-there", mark="far", workspace=every.other_workspace))
    assert every.provider.pane_alive(pane) is True
    if every.name != "fake":
        every.wait_for(lambda: "hello far" in every.provider.capture(pane), "the program's output there")
    assert every.provider.own_workspace() == every.workspace
    every.provider.close_pane(pane)
    assert every.provider.pane_alive(pane) is False


def test_locate_finds_an_open_pane_and_none_once_it_is_gone(every: Harness) -> None:
    ids = every.open()
    found = every.provider.locate(ids, "job-probe")
    assert found is not None and every.pane_of(found) == every.pane_of(ids)
    every.provider.close_pane(every.pane_of(ids))
    assert every.provider.locate(ids, "job-probe") is None


def test_herdr_identity_never_takes_a_bool_for_a_pid(monkeypatch: pytest.MonkeyPatch) -> None:
    """JSON's true is a Python int: a shell PID or a recorded pane_pid of true is no identity (as core.runner_alive and
    mux_shared.pid_alive guard)."""
    provider: Any = mux_provider.provider("herdr", "mux-job")
    monkeypatch.setattr(provider, "herdr", lambda *args, **kwargs: {"process_info": {"shell_pid": True}})
    assert provider.pane_pid("w1:p2") is None
    monkeypatch.setattr(provider, "pane_pid", lambda pane: 1)
    assert provider.owned({"pane_pid": True}, "w1:p2", "job-x", "job-x") is False
    assert provider.owned({"pane_pid": 1}, "w1:p2", "job-x", "job-x") is True

def test_pane_alive_is_true_for_an_open_pane_and_false_once_closed(every: Harness) -> None:
    pane = every.pane_of(every.open())
    assert every.provider.pane_alive(pane) is True
    every.provider.close_pane(pane)
    assert every.provider.pane_alive(pane) is False


def test_list_panes_lists_the_opened_panes_with_their_labels(every: Harness) -> None:
    every.open("job-one")
    every.open("job-two")
    labels = [row.label for row in every.provider.list_panes(every.workspace)]
    assert "job-one" in labels and "job-two" in labels


def test_list_panes_lists_one_workspace_or_with_none_every_workspace(every: Harness) -> None:
    here = every.pane_of(every.open("job-here"))
    there = every.pane_of(every.open("job-there", workspace=every.other_workspace))
    rows = {row.label: row for row in every.provider.list_panes(every.workspace)}
    assert "job-here" in rows and "job-there" not in rows
    assert (rows["job-here"].pane_id, rows["job-here"].workspace_id) == (here, every.workspace)
    rows = {row.label: row for row in every.provider.list_panes(None)}
    assert (rows["job-here"].pane_id, rows["job-here"].workspace_id) == (here, every.workspace)
    assert (rows["job-there"].pane_id, rows["job-there"].workspace_id) == (there, every.other_workspace)
    assert {row.label for row in every.provider.list_panes()} == set(rows)


def test_workspaces_lists_every_workspace_with_its_label(every: Harness) -> None:
    listed = every.provider.workspaces()
    assert listed[every.workspace] == "work" and listed[every.other_workspace] == "other"


def test_open_pane_in_a_workspace_that_is_gone_is_the_workspace_gone_error(every: Harness) -> None:
    gone = {"rex": "session:99-gone", "herdr": "w9"}.get(every.name, "w9")
    with pytest.raises(mux_provider.ProviderError) as refused:
        every.open("svc-probe", workspace=gone)
    assert mux_provider.code_of(refused.value) == mux_provider.WORKSPACE_GONE


def test_rex_names_only_a_missing_session_workspace_gone(rex: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """A rex failure is WORKSPACE_GONE only with rex's not-found status and a session named not found (moved from
    test_mux_rex_service's _session_missing_error case)."""
    provider = rex.provider
    for message, status, gone in (('Error: session target "session:01" not found', 3, True),
                                  ("Error: command not found", 1, False),
                                  ('Error: session target "session:01" not found', 1, False),
                                  ('Error: block target "block:01" not found', 3, False)):
        def fail(*_: object, message: str = message, status: int = status, **__: object) -> dict[str, Any]:
            raise provider._raise(f"rex window failed: {message}", status)

        monkeypatch.setattr(provider, "rex_json", fail)
        with pytest.raises(mux_provider.ProviderError) as refused:
            provider.open_pane(SESSION, "svc-probe", rex.base, ["true"], {})
        assert (mux_provider.code_of(refused.value) == mux_provider.WORKSPACE_GONE) is gone, message


def test_open_workspace_opens_a_labeled_workspace_whose_one_pane_runs_the_command(every: Harness) -> None:
    ids = every.provider.open_workspace("services", "svc-probe", every.base, [sys.executable, "-c", PROGRAM],
                                        {"MARK": "spaced"})
    workspace, pane = str(ids[every.provider.id_keys[-1]]), every.pane_of(ids)
    assert workspace not in (every.workspace, every.other_workspace)
    assert every.provider.workspaces()[workspace] == "services"
    assert [row.label for row in every.provider.list_panes(workspace)] == ["svc-probe"]  # no idle shell left
    assert [row.pane_id for row in every.provider.list_panes(workspace)] == [pane]
    if every.name != "fake":
        every.wait_for(lambda: "hello spaced" in every.output(pane), "the program's output")


def test_herdr_open_workspace_refuses_an_answer_without_a_workspace_and_closes_its_idle_pane(
        monkeypatch: pytest.MonkeyPatch) -> None:
    """A `workspace create` answer naming no workspace is the provider's error, and the idle shell pane it opened is
    closed all the same (moved from test_herdr_service)."""
    provider = mux_provider.provider("herdr", "mux-service")
    calls: list[tuple[str, ...]] = []

    def herdr(*args: str, timeout: float = 30) -> dict[str, Any]:
        calls.append(args)
        return {"workspace": {}, "root_pane": {"pane_id": "ws3:idle"}} if args[:2] == ("workspace", "create") else {}

    monkeypatch.setattr(provider, "herdr", herdr)
    with pytest.raises(mux_provider.ProviderError, match="herdr workspace create returned no workspace_id"):
        provider.open_workspace("services", "svc-web", Path("/tmp"), ["true"], {})
    assert calls[-1] == ("pane", "close", "ws3:idle") and ("tab", "create") not in [call[:2] for call in calls]


BUSY = "import subprocess; subprocess.run(['sleep', '60'])"  # a program whose child holds the foreground


def test_pane_busy_while_a_program_holds_its_foreground_not_once_it_ended_or_gone(harness: Harness) -> None:
    ids = harness.open("svc-busy", program=BUSY)
    pane = harness.pane_of(ids)
    harness.wait_for(lambda: harness.provider.pane_busy(pane), "the program in the foreground")
    record = (harness.load()["blocks"] if harness.name == "rex" else harness.load()["panes"])[pane]
    os.killpg(record["pid"], signal.SIGKILL)
    harness.wait_for(lambda: not harness.provider.pane_busy(pane), "the foreground freed")
    assert harness.provider.pane_busy(harness.gone) is False


def test_the_fake_pane_busy_is_what_the_suite_set(monkeypatch: pytest.MonkeyPatch) -> None:
    fake = FakeProvider()
    pane = fake.add_pane("svc-busy", busy=True)
    assert fake.pane_busy(pane) is True
    fake.table[pane].busy = False
    assert fake.pane_busy(pane) is False
    assert fake.pane_busy("w9:p9") is False


def test_close_pane_closes_it_and_a_gone_pane_is_no_error(every: Harness) -> None:
    pane = every.pane_of(every.open())
    every.provider.close_pane(pane)
    assert not every.provider.pane_alive(pane)
    every.provider.close_pane(pane)  # already gone: no error


def test_describe_names_the_workspace_and_the_pane(every: Harness) -> None:
    assert every.provider.describe(every.caller) == ("work", "coord")
    assert every.provider.describe(every.gone) == ("", "")


def test_describe_finds_a_pane_in_another_workspace_than_the_callers(every: Harness) -> None:
    # On Rex the caller's REX_BLOCK names a block of SESSION: a lookup that kept it would not find the other one.
    pane = every.pane_of(every.open("job-there", workspace=every.other_workspace))
    assert every.provider.describe(pane)[0] == "other"


def test_a_gone_pane_is_the_providers_error_for_input_and_screen(every: Harness) -> None:
    for call in (lambda: every.provider.send_text(every.gone, "x"), lambda: every.provider.send_keys(every.gone, "enter"),
                 lambda: every.provider.capture(every.gone)):
        with pytest.raises(mux_provider.ProviderError):
            call()


# layout ------------------------------------------------------------------------------------------------------

LAYOUT_MEMBERS = ("scope", "fail", "tab_of", "tab_leaves", "area", "arrange", "offload", "other_tabs", "tab_panes",
                  "bring", "gather_destination", "source_panes", "focus", "open_preset")


def test_layout_is_the_tab_layout_the_layout_commands_run_on(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """layout(main) is a mux_layout_plan.LayoutBackend: Rex's over its control API (the session of main), Herdr's
    over the server's socket, which outside Herdr it cannot reach; the commands are mux_layout_plan's over it (the
    adapters' own behavior: test_mux_rex_provider, test_mux_herdr_provider)."""
    import mux_layout_plan

    if every.name == "herdr":
        with pytest.raises(mux_provider.ProviderError, match="HERDR_SOCKET_PATH"):
            every.provider.layout(every.caller)
        monkeypatch.setenv("HERDR_SOCKET_PATH", str(every.base / "herdr.sock"))
    layout = every.provider.layout(every.caller)
    assert all(hasattr(layout, member) for member in LAYOUT_MEMBERS)
    assert layout.scope == ("session" if every.name == "rex" else "workspace")
    assert isinstance(layout.fail("nope"), Exception)
    if every.name == "rex":
        assert layout.rex.session == every.caller  # its calls name main's session through main
    if every.name == "fake":
        others = [every.pane_of(every.open(f"job-{index}")) for index in range(3)]
        layout.add_tab("t1", mux_layout_plan.chain([every.caller, *others], "down"))
        assert mux_layout_plan.run(layout, "main-left", every.caller, []) == "main-left: 4 pane(s)"
        assert mux_layout_plan.leaves(layout.tabs["t1"]) == [every.caller, *others]
        assert mux_layout_plan.run(layout, "offload", every.caller, []) == "moved 3 pane(s) to their own tabs"
        assert mux_layout_plan.run(layout, "collect", every.caller, ["job-0", "job-2"]).startswith("collected 2")


# input and screen ----------------------------------------------------------------------------------------------

def test_a_failures_code_is_readable_whatever_error_factory_the_tool_gave(harness: Harness) -> None:
    provider = mux_provider.provider(harness.name, "mux-job", error=lambda message, code: RuntimeError(message))
    for call in (lambda: provider.capture(harness.gone), lambda: provider.send_keys(harness.gone, "enter")):
        with pytest.raises(RuntimeError) as failed:
            call()
        assert mux_provider.code_of(failed.value) == ("3" if harness.name == "rex" else "pane_not_found")


def test_send_text_reaches_the_pane(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    harness.provider.send_text(pane, "typed words")
    assert harness.input(pane) == "typed words"
    if harness.name == "herdr":  # Herdr 0.9.5: `herdr pane send-text <PANE_ID> <TEXT>` (check_provider_smoke's USAGE)
        assert ["pane", "send-text", pane, "typed words"] in harness.calls()


def test_send_text_follows_a_rex_block_that_moved_to_another_session_once(rex: Harness) -> None:
    harness = rex  # a Herdr pane ID is server-wide: no session to retry in
    pane = harness.pane_of(harness.open(workspace=OTHER_SESSION))
    # The block moved between its inspect and the paste: the first inspect still names its former session.
    harness.edit(lambda data: data.setdefault("stale_inspect", {}).update({pane: SESSION}))
    harness.provider.send_text(pane, "moved words")
    assert harness.input(pane) == "moved words"
    pastes = [json.loads(row[3])["session_id"] for row in harness.calls() if row[:3] == ["api", "call", "block.event"]]
    assert pastes == [SESSION, OTHER_SESSION]


def test_send_keys_reaches_the_pane_one_key_after_another(harness: Harness) -> None:
    pane = harness.pane_of(harness.open())
    harness.provider.send_keys(pane, "down", "enter")
    assert harness.input(pane) == "KEY:down\n\n"


def test_capture_reads_the_panes_output(harness: Harness) -> None:
    pane = harness.pane_of(harness.open(mark="screen"))
    harness.wait_for(lambda: "hello screen" in harness.output(pane), "the program's output")
    assert "hello screen" in harness.provider.capture(pane)


def test_capture_with_lines_reads_the_last_ones(harness: Harness) -> None:
    pane = harness.pane_of(harness.open(program="import sys, time; sys.stdout.write('one\\ntwo\\nthree\\n'); "
                                                 "sys.stdout.flush(); time.sleep(60)"))
    harness.wait_for(lambda: "three" in harness.output(pane), "the program's output")
    assert harness.provider.capture(pane, lines=1) == "three"
    assert harness.provider.capture(pane, lines=2) == "two\nthree"
    assert harness.provider.capture(pane).endswith("one\ntwo\nthree")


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
    assert harness.provider.agent_state(pane) is None  # gone: no state, on every provider


def test_agent_state_of_a_gone_pane_is_none(every: Harness) -> None:
    assert every.provider.agent_state(every.gone) is None


def test_named_agent_state_is_the_state_of_the_agent_called_so(every: Harness) -> None:
    """Herdr (and the fake) find an agent by its name, wherever its pane is; Rex names no agents: None, whatever the
    block's label (a lane's start record is its only registry)."""
    pane = every.pane_of(every.open("fix-auth"))
    if every.name == "rex":
        set_agent(every, pane, "working")
        assert every.provider.agent_state(pane) == "working"
        assert every.provider.named_agent_state("fix-auth") is None
        return
    if every.name == "herdr":
        every.edit(lambda data: data["panes"][pane].update(agent="blocked", agent_name="fix-auth"))
    else:
        assert isinstance(every.provider, FakeProvider)
        every.provider.table[pane].agent, every.provider.table[pane].agent_name = "blocked", "fix-auth"
    assert every.provider.named_agent_state("fix-auth") == "blocked"
    assert every.provider.named_agent_state("fix-other") is None  # no agent called so


def test_agent_read_hint_names_the_command_that_reads_a_named_agent(every: Harness) -> None:
    """No multiplexer call: a hint for a notice, here or through a saved machine."""
    before = every.calls()
    here, there = every.provider.agent_read_hint("fix-auth"), every.provider.agent_read_hint("fix-db", "box2")
    if every.name == "herdr":
        assert (here, there) == ("herdr agent read fix-auth --source recent-unwrapped",
                                 "herdr --machine box2 agent read fix-db --source recent-unwrapped")
    elif every.name == "rex":  # no agent names: the lane tool reads a lane wherever it runs
        assert (here, there) == ("lane read fix-auth", "lane read fix-db")
    else:
        assert "fix-auth" in here and "fix-db" in there and "box2" in there
    assert every.calls() == before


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


def test_events_run_on_the_providers_own_cli_and_fail_as_its_error(harness: Harness,
                                                                   monkeypatch: pytest.MonkeyPatch) -> None:
    if harness.name == "rex":
        # The seam's rex (MUX_JOB_REX), not the lane engine's variables: a stale LANE_REX is not run.
        monkeypatch.setenv("LANE_REX", str(harness.base / "no-such-rex"))
        monkeypatch.setenv("MUX_SERVICE_REX", str(harness.base / "no-such-rex"))
        with harness.provider.events([harness.caller]) as stream:
            assert stream.next(0.1) is None
        assert any(row[:1] == ["events"] for row in harness.calls())
        monkeypatch.setenv("FAKE_REX_NO_EVENTS", "1")  # rex events fails at once
        with pytest.raises(mux_provider.ProviderError, match="rex events"):
            harness.provider.events([harness.caller])
        return
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(harness.base / "no-server.sock"))
    with pytest.raises(mux_provider.ProviderError, match="herdr events"):
        harness.provider.events([HERDR_CALLER])
    path = harness.base / "h.sock"
    server = EventServer(path)
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(path))
    try:
        with harness.provider.events([HERDR_CALLER]) as stream:
            deadline = time.monotonic() + 10
            while not server.clients and time.monotonic() < deadline:
                time.sleep(0.02)
            server.close()  # the server went away: the stream ended
            with pytest.raises(mux_provider.ProviderError, match="herdr events"):
                stream.next(5)
    finally:
        server.close()


def test_an_event_streams_failure_carries_the_events_unavailable_code(harness: Harness,
                                                                     monkeypatch: pytest.MonkeyPatch) -> None:
    """Opening a stream that cannot be used and a stream that ends mid-wait both raise the provider's error with code
    EVENTS_UNAVAILABLE (the lane engine's factory makes that its EventsUnavailable, and polls)."""
    if harness.name == "rex":
        monkeypatch.setenv("FAKE_REX_EVENTS_DIE_AFTER", "0.5")  # `rex events` ends mid-wait
        with harness.provider.events([harness.caller]) as stream:
            with pytest.raises(mux_provider.ProviderError, match="rex events ended") as ended:
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline:
                    stream.next(1)
        assert mux_provider.code_of(ended.value) == EVENTS_UNAVAILABLE
        monkeypatch.setenv("FAKE_REX_NO_EVENTS", "1")
        with pytest.raises(mux_provider.ProviderError) as refused:
            harness.provider.events([harness.caller])
        assert mux_provider.code_of(refused.value) == EVENTS_UNAVAILABLE
        return
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(harness.base / "no-server.sock"))
    with pytest.raises(mux_provider.ProviderError) as refused:
        harness.provider.events([HERDR_CALLER])
    assert mux_provider.code_of(refused.value) == EVENTS_UNAVAILABLE
    path = harness.base / "h.sock"
    server = EventServer(path)
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(path))
    try:
        with harness.provider.events([HERDR_CALLER]) as stream:
            deadline = time.monotonic() + 10
            while not server.clients and time.monotonic() < deadline:
                time.sleep(0.02)
            server.close()
            with pytest.raises(mux_provider.ProviderError) as ended:
                stream.next(5)
        assert mux_provider.code_of(ended.value) == EVENTS_UNAVAILABLE
    finally:
        server.close()


def _bare_error(message: str, code: str | None) -> Exception:
    """An error factory that keeps no code (mux_provider.ErrorFactory): only coded() makes it readable."""
    return RuntimeError(message)


def _lane_error(message: str, code: str | None) -> Exception:
    from mux_lane.events import provider_error
    return provider_error(message, code)


@pytest.mark.parametrize("factory", [_bare_error, _lane_error], ids=["bare", "lane"])
def test_an_event_streams_failure_code_is_readable_whatever_error_factory_the_tool_gave(
        every: Harness, factory: mux_provider.ErrorFactory, monkeypatch: pytest.MonkeyPatch) -> None:
    """A stream that cannot be opened and one that ends mid-wait raise the tool's error with code_of
    EVENTS_UNAVAILABLE, whatever the factory kept (a bare RuntimeError, the lane engine's EventsUnavailable); the
    in-memory fake's check_events too, and its other failures keep their codes."""
    from mux_lane.events import EventsUnavailable

    expected = EventsUnavailable if factory is _lane_error else RuntimeError

    def refused(call: Callable[[], object]) -> None:
        with pytest.raises(expected) as failed:
            call()
        assert mux_provider.code_of(failed.value) == EVENTS_UNAVAILABLE

    if every.name == "fake":
        fake = FakeProvider(error=factory)
        fake.streams = False
        refused(lambda: fake.events(["p1"]))
        refused(fake.check_events)
        with pytest.raises(Exception) as gone:
            fake.close_lane("p404")
        assert mux_provider.code_of(gone.value) == "pane_not_found"
        return
    provider = mux_provider.provider(every.name, "mux-job", error=factory)
    if every.name == "rex":
        monkeypatch.setenv("FAKE_REX_EVENTS_DIE_AFTER", "0.5")  # `rex events` ends mid-wait

        def ended_rex() -> None:
            with provider.events([every.caller]) as stream:
                deadline = time.monotonic() + 10
                while time.monotonic() < deadline:
                    stream.next(1)
        refused(ended_rex)
        monkeypatch.setenv("FAKE_REX_NO_EVENTS", "1")
        refused(lambda: provider.events([every.caller]))
        return
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(every.base / "no-server.sock"))
    refused(lambda: provider.events([HERDR_CALLER]))
    path = every.base / "h.sock"
    server = EventServer(path)
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(path))
    try:
        def ended_herdr() -> None:
            with provider.events([HERDR_CALLER]) as stream:
                deadline = time.monotonic() + 10
                while not server.clients and time.monotonic() < deadline:
                    time.sleep(0.02)
                server.close()
                stream.next(5)
        refused(ended_herdr)
    finally:
        server.close()


def test_the_lane_engines_event_failures_carry_the_events_unavailable_code(monkeypatch: pytest.MonkeyPatch,
                                                                          tmp_path: Path) -> None:
    """The lane backends' check_events and the lane's Rex stream raise EventsUnavailable with code_of
    EVENTS_UNAVAILABLE: no rex to run, no herdr_events, no Herdr socket."""
    import mux_lane.backend_herdr as lane_herdr
    import mux_lane.backend_rex as lane_rex
    from mux_lane.events import EventsUnavailable

    for key in ("LANE_REX", "MUX_SERVICE_REX"):
        monkeypatch.delenv(key, raising=False)
    monkeypatch.setenv("PATH", str(tmp_path / "empty"))
    monkeypatch.setenv("HOME", str(tmp_path))  # no Rex.app under it
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(tmp_path / "no-server.sock"))
    calls: list[Callable[[], object]] = [lane_rex.RexBackend().check_events, lambda: lane_rex.RexStream(["block:01"])]
    if lane_herdr.EVENTS is not None:
        calls.append(lane_herdr.HerdrBackend().check_events)  # no socket
    for call in calls:
        with pytest.raises(EventsUnavailable) as failed:
            call()
        assert mux_provider.code_of(failed.value) == EVENTS_UNAVAILABLE
    monkeypatch.setattr(lane_herdr, "EVENTS", None)
    with pytest.raises(EventsUnavailable) as failed:
        lane_herdr.HerdrBackend().check_events()
    assert mux_provider.code_of(failed.value) == EVENTS_UNAVAILABLE


def test_herdr_events_without_the_event_module_are_the_providers_error(monkeypatch: pytest.MonkeyPatch,
                                                                      tmp_path: Path) -> None:
    """A Herdr provider whose herdr_events failed to import has no event stream: its error (EVENTS_UNAVAILABLE),
    never an AttributeError on the missing module."""
    import mux_herdr.provider as herdr_provider
    import mux_lane.backend_herdr as lane_herdr

    monkeypatch.setattr(herdr_provider, "herdr_events", None, raising=False)
    monkeypatch.setattr(lane_herdr, "EVENTS", None)  # the lane engine's own view of the module: missing too
    monkeypatch.setenv("HERDR_SOCKET_PATH", str(tmp_path / "h.sock"))
    with pytest.raises(mux_provider.ProviderError, match="herdr events: herdr_events is not available") as refused:
        mux_provider.provider("herdr", "mux-job").events(["w1:p1"])
    assert mux_provider.code_of(refused.value) == EVENTS_UNAVAILABLE


# the lane provider (mux_provider.LaneProvider): the lane engine's backends over the same fakes ---------------------

def lane_provider(every: Harness, monkeypatch: pytest.MonkeyPatch) -> mux_provider.LaneProvider:
    """The harness's lane provider: the lane engine's backend over its fake (lane records under its base), or the
    in-memory fake itself."""
    if every.name == "fake":
        return every.provider  # type: ignore[return-value]
    monkeypatch.setenv("XDG_STATE_HOME", str(every.base / "xdg"))
    for key in ("CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "ANTIGRAVITY_CONVERSATION_ID"):
        monkeypatch.delenv(key, raising=False)  # Herdr's own_pane looks for the caller's harness session first
    if every.name == "rex":
        from mux_lane.backend_rex import RexBackend
        monkeypatch.setenv("LANE_REX", str(every.bin / "rex"))
        return RexBackend()
    from mux_lane.backend_herdr import HerdrBackend
    return HerdrBackend()


def test_a_lane_providers_attributes_and_own_pane(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """`unresponsive` names a code, `restores_identity` is a bool, own_pane is the caller's pane as one row."""
    lanes = lane_provider(every, monkeypatch)
    assert isinstance(lanes.unresponsive, str) and lanes.unresponsive
    assert isinstance(lanes.restores_identity, bool)
    own = lanes.own_pane()
    assert {"pane_id", "tab_id", "workspace_id", "label"} <= set(own)
    assert (own["pane_id"], own["workspace_id"]) == (every.caller, every.workspace)


def test_open_lane_labels_the_pane_after_the_lane_and_close_lane_refuses_a_gone_one(
        every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """open_lane: the lane's tab and pane, the pane listed by panes() with the lane's label; close_lane closes it,
    and a second close is the error ending "(pane_not_found)" (unlike Provider.close_pane)."""
    lanes = lane_provider(every, monkeypatch)
    cwd = every.base / "project"
    cwd.mkdir()
    opened = lanes.open_lane("lane-k", every.workspace, str(cwd), None, moved_cwd=False,
                             env={"LOOMATIC_LANE": "lane-k"}, argv=[sys.executable, "-c", "pass"], generation="g1")
    pane = opened["root_pane"]["pane_id"]
    assert pane and opened["tab"]["tab_id"]
    assert {"pane_id": pane, "label": "lane-k"} in [{key: row.get(key) for key in ("pane_id", "label")}
                                                     for row in lanes.panes()]
    lanes.close_lane(pane)
    assert pane not in [row.get("pane_id") for row in lanes.panes()]
    with pytest.raises(Exception) as gone:
        lanes.close_lane(pane)
    assert str(gone.value).endswith("(pane_not_found)"), str(gone.value)


def test_panes_takes_one_bound_for_the_whole_listing(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """panes(timeout=...) (lane start's count, admission.Listing): within the bound, the same rows as panes()."""
    lanes = lane_provider(every, monkeypatch)
    assert {row.get("pane_id") for row in lanes.panes(timeout=30.0)} == {row.get("pane_id") for row in lanes.panes()}
    assert every.caller in {row.get("pane_id") for row in lanes.panes(timeout=30.0)}


def test_a_lane_with_no_agent_is_agent_not_found(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    lanes = lane_provider(every, monkeypatch)
    assert lanes.look("lane-none", restore=False) == (None, None, "agent_not_found", None)
    assert lanes.named_agent("lane-none") is None


def test_events_unavailable_and_check_events_agree(every: Harness, monkeypatch: pytest.MonkeyPatch,
                                                   tmp_path: Path) -> None:
    """A reason from events_unavailable means check_events raises the factory's error with code EVENTS_UNAVAILABLE
    (the lane engine's: EventsUnavailable); with the stream usable here both pass."""
    from mux_lane.events import EventsUnavailable

    lanes = lane_provider(every, monkeypatch)
    if every.name == "herdr":  # the stream's socket: check_events asks for it, events_unavailable only the module
        listening = socket.socket(socket.AF_UNIX)
        listening.bind(str(every.base / "h.sock"))
        monkeypatch.setenv("HERDR_SOCKET_PATH", str(every.base / "h.sock"))
        stack = contextlib.closing(listening)
    else:
        stack = contextlib.nullcontext()
    with stack:
        assert lanes.events_unavailable() is None
        lanes.check_events()
    if every.name == "fake":
        every.provider.streams = False  # type: ignore[attr-defined]
    elif every.name == "rex":
        for key in ("LANE_REX", "MUX_SERVICE_REX"):
            monkeypatch.delenv(key, raising=False)
        monkeypatch.setenv("PATH", str(tmp_path / "empty"))
        monkeypatch.setenv("HOME", str(tmp_path))  # no Rex.app under it
    else:
        import mux_lane.backend_herdr as lane_herdr
        monkeypatch.setattr(lane_herdr, "EVENTS", None)
    assert lanes.events_unavailable()
    with pytest.raises(mux_provider.ProviderError if every.name == "fake" else EventsUnavailable) as refused:
        lanes.check_events()
    assert mux_provider.code_of(refused.value) == EVENTS_UNAVAILABLE


def test_a_set_wakeup_ends_a_streams_next_at_once(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """EventStream.wake_on: a Wakeup set while next() waits ends it with None, long before its timeout."""
    from mux_lane.events import Waker

    server = None
    if every.name == "herdr":
        server = EventServer(every.base / "h.sock")
        monkeypatch.setenv("HERDR_SOCKET_PATH", str(every.base / "h.sock"))
    waker = Waker()
    try:
        with every.provider.events([every.caller]) as stream:
            stream.wake_on(waker)
            if server is not None:
                deadline = time.monotonic() + 10
                while not server.clients and time.monotonic() < deadline:
                    time.sleep(0.02)
            timer = threading.Timer(0.3, waker.set)
            timer.start()
            started = time.monotonic()
            try:
                assert stream.next(20) is None
            finally:
                timer.cancel()
            assert time.monotonic() - started < 5
    finally:
        waker.close()
        if server is not None:
            server.close()


def test_rex_agent_state_is_the_latest_root_record_whatever_its_stamps_form() -> None:
    """Several root program status records: the latest by its time, whatever its fraction width or offset; an
    unreadable stamp sorts below every readable one; a child record never counts."""
    import mux_rex.provider as rex_provider

    records = [
        {"state": "idle", "updated_at": "2026-12-16T09:00:00.123456789Z"},  # nanoseconds, UTC
        {"state": "working", "updated_at": "2026-12-16T10:00:00.5+01:00"},  # 09:00:00.5 UTC: the latest
        {"state": "blocked", "updated_at": "2026-12-16T08:59:59.999Z"},
        {"state": "done", "updated_at": "not a time"},
        {"state": "error", "updated_at": "2026-12-16T09:30:00Z", "id": "child"},  # a child record
    ]
    assert rex_provider.root_status({"records": records}) == records[1]
    assert rex_provider.root_status({"records": [records[3], records[2]]}) == records[2]
    assert rex_provider.root_status({"records": [records[3]]}) == records[3]
    assert rex_provider.root_status({"records": [records[4]]}) is None
    assert sorted(records[:4], key=rex_provider.stamp_key) == [records[3], records[2], records[0], records[1]]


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


def test_notify_shortens_a_long_body_unless_asked_for_the_whole(harness: Harness,
                                                                 capfd: pytest.CaptureFixture[str]) -> None:
    """Herdr: a body's first and last lines, at most 400 characters (NOTIFY_MAX); `whole`: every line, uncut. Rex's
    OSC 9 keeps its terminal limit either way."""
    long = "x" * 500
    if harness.name == "rex":
        for whole in (False, True):
            harness.provider.notify("t", f"first\n{long}", here=True, whole=whole)
        first, second = capfd.readouterr().out.split("\x07")[:2]
        assert first == second and first.startswith("\x1b]9;first x")
        return
    harness.provider.notify("t", f"first\nmiddle\n{long}")
    harness.provider.notify("t", f"first\nmiddle\n{long}", whole=True)
    assert [body for _, body, _ in harness.load()["notices"]] == [f"first … {long}"[:397] + "...",
                                                                 f"first middle {long}"]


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


def test_sidebar_status_child_record_goes_to_the_rex_callers_terminal(rex: Harness,
                                                                      monkeypatch: pytest.MonkeyPatch) -> None:
    # Herdr's child record is display metadata: test_sidebar_status_shows_a_programs_state_beside_its_pane.
    harness = rex
    master, slave = os.openpty()
    try:
        monkeypatch.setenv("MUX_NOTICE_TTY", os.ttyname(slave))
        harness.provider.sidebar_status({"block_id": REX_CALLER}, "", "lane-heavy", "working", "queued",
                                        record="lane-heavy-7", badge="heavy: queued")
        assert select.select([master], [], [], 5)[0]
        body = OSC7501.findall(os.read(master, 4096).decode())
        pairs = dict(pair.split("=", 1) for pair in body[0].split(":"))
        assert (pairs["state"], pairs["app"], pairs["id"]) == ("working", "lane-heavy", "lane-heavy-7")
        assert base64.b64decode(pairs["msg"]).decode() == "queued"
        monkeypatch.setenv("HERDR_ENV", "1")  # a Herdr pane nested in the block: its own status, not the block's
        harness.provider.sidebar_status({"block_id": REX_CALLER}, "", "lane-heavy", "clear", record="lane-heavy-7")
        assert not select.select([master], [], [], 0.3)[0]
    finally:
        os.close(master)
        os.close(slave)


def test_sidebar_status_never_fails_its_caller(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    key = every.provider.id_keys[0]
    every.provider.sidebar_status({key: every.gone}, "", "lane-heavy", "working", "queued", record="r1", badge="b")
    every.provider.sidebar_status({key: every.gone, "pane_pid": 1}, "job-x", "loomatic:mux-job", "clear")
    monkeypatch.setenv("MUX_JOB_HERDR", str(every.base / "no-such-herdr"))
    monkeypatch.setenv("MUX_JOB_REX", str(every.base / "no-such-rex"))
    every.provider.sidebar_status({key: every.caller}, "", "lane-heavy", "working", "queued", record="r1", badge="b")


def test_prepare_notify_keeps_what_a_later_notice_needs(harness: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("MUX_NOTICE_TTY", raising=False)  # the hygiene's "none": as a caller with nothing chosen
    harness.provider.prepare_notify()  # it only remembers: no notice is written anywhere
    if harness.name == "rex":  # the caller's terminal, remembered ("none" outside a Rex block's terminal)
        assert os.environ.get("MUX_NOTICE_TTY")
        monkeypatch.setenv("MUX_NOTICE_TTY", "/dev/pts/chosen")
        harness.provider.prepare_notify()
        assert os.environ["MUX_NOTICE_TTY"] == "/dev/pts/chosen"  # an explicit one stays
    else:  # a Herdr notification needs nothing from the caller's terminal
        assert "MUX_NOTICE_TTY" not in os.environ and "MUX_NOTICE_TTY_ANCHOR" not in os.environ


# presentation -------------------------------------------------------------------------------------------------

def test_where_names_the_place_the_label_and_every_id(every: Harness) -> None:
    ids = every.open("job-where")
    text = every.provider.where("job-where", ids)
    assert "job-where" in text
    assert all(str(ids[key]) in text for key in every.provider.id_keys)


def test_read_hint_names_the_listed_pane_and_how_to_read_it(every: Harness) -> None:
    every.open("job-read", workspace=every.other_workspace)
    row = next(row for row in every.provider.list_panes(None) if row.label == "job-read")
    subject, command = every.provider.read_hint(row, every.workspace)
    if every.name == "rex":  # a window, read in its own session (not the workspace the caller passed)
        assert (subject, command) == (f"window {row.window_id}", f"rex capture -w {row.window_id} -s {OTHER_SESSION}")
    elif every.name == "herdr":
        assert (subject, command) == (f"pane {row.pane_id}", f"herdr pane read {row.pane_id} --source recent")
    else:
        assert row.pane_id and row.pane_id in subject and row.pane_id in command


def test_child_env_names_the_seams_cli(harness: Harness) -> None:
    variable = {"rex": "MUX_JOB_REX", "herdr": "MUX_JOB_HERDR"}[harness.name]
    assert harness.provider.child_env() == {variable: str(harness.bin / harness.name)}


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


def test_a_lane_providers_pane_busy_is_false_once_the_pane_is_gone(every: Harness, monkeypatch: pytest.MonkeyPatch) -> None:
    """Provider.pane_busy's contract ("False once the pane is gone") holds for the lane engine's providers too, whose
    error factory sets a numeric `code` beside the coded `mux_code`."""
    assert lane_provider(every, monkeypatch).pane_busy(every.gone) is False


# the layout commands over each provider's adapter (moved from test_mux_conformance_layout.py, #211) --------------
#
# The same mux_layout_plan commands (apply, collect, gather, run) over RexLayout and HerdrLayout on their fakes
# (fake_layouts.py), and mux-layout's command end to end through mux_shared.seam_env: the exact tree, the calls each
# adapter makes, the refusals before any move.

@pytest.mark.parametrize("backend", BACKEND_NAMES)
@pytest.mark.parametrize("template", ["main-left", "main-top", "grid"])
def test_layout_apply_templates_produce_planned_tree(backend: str, template: str) -> None:
    initial = chain(["p1", "p2", "p3", "p4"], "right")
    driver = LayoutDriver(backend, {"t1": initial})

    report = mux_layout_plan.apply(driver.adapter, template, "p1")
    assert report == f"{template}: 4 pane(s)"

    expected = plan(template, "p1", ["p2", "p3", "p4"], DESKTOP)
    actual = driver.trees()["t1"]
    _assert_trees_equal(actual, expected)
    assert leaves(actual) == ["p1", "p2", "p3", "p4"]


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_reapply_same_shape_only_resizes(backend: str) -> None:
    # Already has main-left shape, but with skewed ratios (0.25 / 0.25).
    skewed = Split("right", 0.25, "p1", Split("down", 0.25, "p2", "p3"))
    driver = LayoutDriver(backend, {"t1": skewed})

    report = mux_layout_plan.apply(driver.adapter, "main-left", "p1")
    assert report == "main-left: 3 pane(s)"
    _assert_trees_equal(driver.trees()["t1"], plan("main-left", "p1", ["p2", "p3"], DESKTOP))

    calls = driver.call_names()
    if backend == "rex":
        assert "session.resize_pane" in calls
        assert "session.detach_block" not in calls
        assert "session.move_block" not in calls
    else:
        assert "layout.set_split_ratio" in calls
        assert "pane.move" not in calls


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_apply_rebuild_uses_backend_call_sequence(backend: str) -> None:
    # Vertical stack -> main-left requires a full rebuild on both adapters.
    stacked = chain(["p1", "p2", "p3"], "down")
    driver = LayoutDriver(backend, {"t1": stacked})

    mux_layout_plan.apply(driver.adapter, "main-left", "p1")
    calls = driver.call_names()
    if backend == "rex":
        detach_idx = [i for i, c in enumerate(calls) if c == "session.detach_block"]
        move_idx = [i for i, c in enumerate(calls) if c == "session.move_block"]
        assert len(detach_idx) == 2 and len(move_idx) == 2
        assert max(detach_idx) < min(move_idx), f"Rex must detach all others before moving them back: {calls}"
    else:
        moves = driver.fake.moves
        assert len(moves) == 4  # 2 to holding tab, 2 back to t1
        assert moves[0][1]["type"] == "new_tab" and moves[0][1]["label"] == herdr_layout.HOLDING_LABEL
        assert moves[1][1]["type"] == "tab" and moves[1][1]["tab_id"] != "t1"
        assert all(m[1]["type"] == "tab" and m[1]["tab_id"] == "t1" for m in moves[2:])
        assert "layout.set_split_ratio" in calls


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_offload_and_noop_when_alone(backend: str) -> None:
    initial = chain(["p1", "p2", "p3"], "right")
    driver = LayoutDriver(backend, {"t1": initial}, labels={"p1": "coord", "p2": "api", "p3": "web"})

    report = mux_layout_plan.apply(driver.adapter, "offload", "p1")
    assert report == "moved 2 pane(s) to their own tabs"

    trees = driver.trees()
    assert trees["t1"] == "p1", "main pane must remain alone in its tab"
    assert len(trees) == 3
    other_tab_panes = {driver.tab_labels()[tid]: leaves(root) for tid, root in trees.items() if tid != "t1"}
    assert other_tab_panes == {"api": ["p2"], "web": ["p3"]}

    if backend == "rex":
        calls = driver.call_names()
        assert calls.count("session.new_window") == 2
        assert calls.count("block.close") == 2  # placeholders closed

    again = mux_layout_plan.apply(driver.adapter, "offload", "p1")
    assert again == "nothing to offload"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_collect_by_label_suffix_and_full_id(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"tab:main": "p1", "tab:alpha-1": "p2", "tab:beta-2": Split("down", 0.5, "p3", "p4")},
        tab_labels={"tab:main": "coord", "tab:alpha-1": "workers", "tab:beta-2": "review"},
    )

    # Collect by label ("workers") and unique ID suffix ("beta-2").
    report = mux_layout_plan.collect(driver.adapter, "p1", ["workers", "beta-2"])
    assert report == "collected 3 pane(s) from 2 tab(s) beside p1"

    trees = driver.trees()
    assert list(trees.keys()) == ["tab:main"]
    _assert_trees_equal(trees["tab:main"], plan("main-left", "p1", ["p2", "p3", "p4"], DESKTOP))


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_collect_refuses_unknown_target_without_moving(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": "p1", "t2": "p2"},
        tab_labels={"t1": "coord", "t2": "worker"},
    )
    before = driver.trees()
    with pytest.raises(driver.error_type):
        mux_layout_plan.collect(driver.adapter, "p1", ["nonexistent"])
    assert driver.trees() == before


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_gather_moves_panes_and_focuses_destination(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("right", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "a", "p2": "b", "p3": "dest-pane"},
        tab_labels={"t1": "src", "t2": "dst"},
    )

    report = mux_layout_plan.gather(driver.adapter, "p1", "dest-pane")
    assert report == "gathered 2 pane(s) beside p3"

    trees = driver.trees()
    assert list(trees.keys()) == ["t2"]
    _assert_trees_equal(trees["t2"], plan("main-left", "p3", ["p1", "p2"], DESKTOP))
    assert driver.fake.focused == "p3"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_gather_refuses_same_tab_target(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("right", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "a", "p2": "b", "p3": "c"},
    )
    before = driver.trees()
    with pytest.raises(driver.error_type):
        mux_layout_plan.gather(driver.adapter, "p1", "p2")
    assert driver.trees() == before


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_layout_run_dispatches_all_commands(backend: str) -> None:
    driver = LayoutDriver(
        backend,
        {"t1": Split("down", 0.5, "p1", "p2"), "t2": "p3"},
        labels={"p1": "main", "p2": "side", "p3": "other"},
        tab_labels={"t1": "one", "t2": "two"},
    )

    assert mux_layout_plan.run(driver.adapter, "main-left", "p1", []) == "main-left: 2 pane(s)"
    assert mux_layout_plan.run(driver.adapter, "collect", "p1", ["two"]) == "collected 1 pane(s) from 1 tab(s) beside p1"
    assert mux_layout_plan.run(driver.adapter, "offload", "p1", []) == "moved 2 pane(s) to their own tabs"
    assert leaves(driver.trees()["t1"]) == ["p1"]


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_mux_layout_cli_apply_offload_collect_roundtrip(backend: str) -> None:
    # Keep Unix socket paths well under macOS's 104-byte AF_UNIX limit.
    with tempfile.TemporaryDirectory(prefix="mlc-", dir="/tmp" if Path("/tmp").is_dir() else None) as raw:
        tmp = Path(raw)
        bin_dir = tmp / "bin"
        bin_dir.mkdir()
        home = tmp / "home"
        home.mkdir()

        base_env = {
            "PATH": system_path(),
            "HOME": str(home),
            "LANG": "C.UTF-8",
            "LC_ALL": "C.UTF-8",
            "PYTHONDONTWRITEBYTECODE": "1",
        }
        env = seam_env("mux-layout", backend, bin_dir, base_env, commands_dir=HERDR_BIN)
        server: _HerdrSocketServer | None = None

        if backend == "herdr":
            fake_herdr = FakeHerdr(
                {"t1": Split("down", 0.5, "p1", "p2")},
                labels={"p1": "coord", "p2": "worker"},
            )
            sock_path = tmp / "h.sock"
            server = _HerdrSocketServer(sock_path, fake_herdr)
            env.update({"HERDR_SOCKET_PATH": str(sock_path), "HERDR_PANE_ID": "p1", "HERDR_ENV": "1"})
        else:
            rex_script = bin_dir / "rex"
            rex_script.write_text(f"#!{sys.executable}\n{FAKE_REX_LAYOUT_BODY}", encoding="utf-8")
            rex_script.chmod(0o755)
            state_file = tmp / "rex-layout.json"
            log_file = tmp / "rex-layout.jsonl"
            log_file.touch()
            state_file.write_text(json.dumps({
                "session_id": "session:s1",
                "active": "window:w1",
                "windows": [{
                    "window_id": "window:w1",
                    "label": "main",
                    "focused": "block:b1",
                    "layout": {
                        "split": {
                            "split_id": "split:1",
                            "direction": "vertical",
                            "ratio": 0.5,
                            "before": {"block_id": "block:b1"},
                            "after": {"block_id": "block:b2"},
                        }
                    },
                    "blocks": {"block:b1": "coord", "block:b2": "worker"},
                }],
                "detached": [],
                "detached_labels": {},
                "sizes": {"block:b1": [258, 39, True], "block:b2": [258, 40, True]},
                "titles": {},
                "next": 0,
            }), encoding="utf-8")
            env.update({"REX_BLOCK": "block:b1", "FAKE_REX_STATE": str(state_file), "FAKE_REX_LOG": str(log_file)})

        try:
            def run_cli(*args: str) -> subprocess.CompletedProcess[str]:
                return subprocess.run(
                    [sys.executable, str(LAYOUT_LAUNCHER), *args],
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=20.0,
                    check=False,
                )

            r_apply = run_cli("main-left")
            assert r_apply.returncode == 0, r_apply.stdout + r_apply.stderr
            assert "main-left: 2 pane(s)" in r_apply.stdout

            r_offload = run_cli("offload")
            assert r_offload.returncode == 0, r_offload.stdout + r_offload.stderr
            assert "moved 1 pane(s) to their own tabs" in r_offload.stdout

            r_collect = run_cli("collect", "worker")
            assert r_collect.returncode == 0, r_collect.stdout + r_collect.stderr
            assert "collected 1 pane(s) from 1 tab(s)" in r_collect.stdout
        finally:
            if server is not None:
                server.close()


# the typed interfaces, the capability table and the seams (moved from test_mux_conformance_contracts.py, #211) -----
#
# Both lane backends satisfy the LaneBackend Protocol (and their streams EventStream), structurally and through
# basedpyright (check_lane_types.py), which rejects a class missing one member; mux_shared.Capability and CAPABILITIES
# match docs/mux.md's "Capability differences" table row by row, and every tool's provider declares them;
# require_capability's exit 69; mux_shared.SEAMS and seam_env aligned with mux_dispatch.core.

ROOT = Path(__file__).resolve().parents[4]
DOCS_MUX = ROOT / "docs/mux.md"


def _load_script_module(name: str, path: Path) -> Any:
    """Load an executable Python tool script without writing bytecode."""
    loaded = sys.modules.get(name)
    if loaded is not None:
        return loaded
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec is not None
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    loader.exec_module(module)
    return module


def _protocol_members(proto: type[Protocol]) -> tuple[set[str], set[str]]:
    """(attribute names, method names) a typing.Protocol declares, with those of the Protocols it extends
    (LaneBackend, mux_provider.LaneProvider, is every mux_provider.Provider member and a lane's agents)."""
    attrs: set[str] = set()
    methods: set[str] = set()
    for klass in proto.__mro__:
        if klass in (object, Protocol, Generic) or not getattr(klass, "_is_protocol", False):
            continue
        attrs |= set(klass.__dict__.get("__annotations__", {}).keys())
        methods |= {
            name for name, value in klass.__dict__.items()
            if callable(value) and (name in ("__enter__", "__exit__") or not name.startswith("_"))
        }
    return attrs, methods


def _parse_docs_capability_table() -> list[dict[str, str]]:
    """Parse docs/mux.md's '### Capability differences' markdown table."""
    lines = DOCS_MUX.read_text(encoding="utf-8").splitlines()
    heading = "### Capability differences"
    start = next((idx for idx, line in enumerate(lines) if line.strip() == heading), None)
    assert start is not None, f"{heading!r} section not found in {DOCS_MUX}"

    table_lines: list[str] = []
    for line in lines[start + 1:]:
        stripped = line.strip()
        if stripped.startswith("#"):
            break
        if stripped.startswith("|"):
            table_lines.append(stripped)
        elif table_lines:
            break

    assert len(table_lines) >= 3, f"expected markdown table under {heading!r}"
    headers = [cell.strip() for cell in table_lines[0].strip("|").split("|")]
    assert headers[:4] == ["Capability", "Flag", "Rex", "Herdr"], f"unexpected table headers: {headers}"

    rows: list[dict[str, str]] = []
    for raw in table_lines[2:]:
        cells = [cell.strip() for cell in raw.strip("|").split("|")]
        assert len(cells) >= 4, f"malformed capability row: {raw!r}"
        rows.append({
            "capability": cells[0],
            "flag_cell": cells[1],
            "rex": cells[2],
            "herdr": cells[3],
        })
    return rows


# ---------------------------------------------------------------------------
# LaneBackend, EventStream and LayoutBackend Protocol conformance
# ---------------------------------------------------------------------------

@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_lane_backend_satisfies_protocol_structurally(backend: str) -> None:
    instance = lane_backend.named(backend)
    assert instance.name == backend
    assert instance.label == BACKEND_LABELS[backend]
    assert instance.capabilities == CAPABILITIES[backend]
    assert isinstance(instance.unresponsive, str) and instance.unresponsive
    assert isinstance(instance.restores_identity, bool)

    attrs, methods = _protocol_members(LaneBackend)
    assert attrs and methods, "LaneBackend must declare attributes and methods"
    for attr in sorted(attrs):
        assert hasattr(instance, attr), f"{backend} backend missing LaneBackend attribute {attr!r}"
    for method in sorted(methods):
        member = getattr(instance, method, None)
        assert callable(member), f"{backend} backend missing callable LaneBackend method {method!r}"
        proto_sig = inspect.signature(getattr(LaneBackend, method))
        impl_sig = inspect.signature(member)
        # Drop `self` from the Protocol unbound function signature.
        proto_params = list(proto_sig.parameters.values())[1:]
        impl_params = list(impl_sig.parameters.values())
        proto_required = [
            p.name for p in proto_params
            if p.default is inspect.Parameter.empty and p.kind not in (
                inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD
            )
        ]
        impl_required = [
            p.name for p in impl_params
            if p.default is inspect.Parameter.empty and p.kind not in (
                inspect.Parameter.VAR_POSITIONAL, inspect.Parameter.VAR_KEYWORD
            )
        ]
        assert len(impl_required) <= len(proto_required), (
            f"{backend}.{method} requires more arguments ({impl_required}) than LaneBackend ({proto_required})"
        )


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_lane_backend_using_switches_current(backend: str) -> None:
    with lane_backend.using(backend):
        assert lane_backend.current_name() == backend
        assert lane_backend.current() is lane_backend.named(backend)


@pytest.mark.parametrize("stream_cls", [HerdrStream, RexStream], ids=["herdr", "rex"])
def test_event_stream_satisfies_protocol(stream_cls: type[Any]) -> None:
    _, methods = _protocol_members(EventStream)
    assert methods == {"__enter__", "__exit__", "next", "wake_on"}
    for method in sorted(methods):
        assert callable(getattr(stream_cls, method, None)), f"{stream_cls.__name__} missing EventStream.{method}"


def test_layout_adapters_satisfy_layout_backend_protocol() -> None:
    herdr_layout_mod = _load_script_module("_conformance_herdr_layout", ROOT / "tools/mux/bin/herdr-layout")
    attrs, methods = _protocol_members(mux_layout_plan.LayoutBackend)
    assert attrs and methods
    for name, cls in (("herdr", herdr_layout_mod.HerdrLayout), ("rex", rex_layout.RexLayout)):
        for attr in sorted(attrs):
            assert hasattr(cls, attr), f"{name} adapter {cls.__name__} missing LayoutBackend attribute {attr!r}"
        for method in sorted(methods):
            assert callable(getattr(cls, method, None)), f"{name} adapter {cls.__name__} missing {method!r}"


def test_missing_lane_backend_member_is_detected_structurally() -> None:
    """Dropping a single member from a complete backend class is detected against LaneBackend."""
    attrs, methods = _protocol_members(LaneBackend)
    required = attrs | methods

    class Incomplete(HerdrBackend):
        pass

    # Verify the full class passes, and removing a member is caught.
    present_full = {m for m in required if hasattr(Incomplete, m)}
    assert present_full == required

    # Simulate a backend lacking `close_lane`.
    attrs_dict = {m: getattr(HerdrBackend, m) for m in required if m != "close_lane"}
    stripped = type("StrippedBackend", (), attrs_dict)
    missing = required - {m for m in required if hasattr(stripped, m)}
    assert missing == {"close_lane"}


def test_basedpyright_enforces_lane_backend_protocol_and_rejects_missing_member() -> None:
    basedpyright = shutil.which("basedpyright")
    if basedpyright is None:
        if check_lane_types.in_ci():
            pytest.fail("basedpyright must be installed in CI to enforce LaneBackend")
        pytest.skip("basedpyright is not on PATH on this workstation")

    # 1. The real gate passes on the branch head.
    assert check_lane_types.main() == 0

    # 2. Both real backends satisfy LaneBackend with zero diagnostics, while a backend missing a single
    #    Protocol member (`close_lane`) is rejected as a type error.
    probe = """from __future__ import annotations
from mux_lane.backend import EventStream, LaneBackend
from mux_lane.backend_herdr import HerdrBackend, HerdrStream
from mux_lane.backend_rex import RexBackend, RexStream

def real_backends() -> tuple[LaneBackend, LaneBackend]:
    return HerdrBackend(), RexBackend()

def real_streams(h: HerdrStream, r: RexStream) -> tuple[EventStream, EventStream]:
    return h, r

class MissingCloseLane:
@@MEMBERS@@

def broken() -> LaneBackend:
    return MissingCloseLane()  # expect error: missing close_lane
"""
    attrs, methods = _protocol_members(LaneBackend)
    assert "close_lane" in methods
    members = "\n".join(f"    {name} = HerdrBackend.{name}" for name in sorted((attrs | methods) - {"close_lane"}))
    probe = probe.replace("@@MEMBERS@@", members)
    with tempfile.TemporaryDirectory(prefix="conformance-types-") as raw:
        probe_dir = Path(raw)
        (probe_dir / check_lane_types.PROBE_NAME).write_text(probe, encoding="utf-8")
        diagnostics = check_lane_types.run(basedpyright, probe_dir)

    probe_diags = [d for d in diagnostics if Path(d.get("file", "")).name == check_lane_types.PROBE_NAME]
    other_diags = [d for d in diagnostics if d not in probe_diags]
    assert not other_diags, f"unexpected diagnostics in lane modules: {other_diags}"
    expected_line = next(n for n, line in enumerate(probe.splitlines(), 1) if "# expect error:" in line)
    probe_lines = [d.get("range", {}).get("start", {}).get("line", -1) + 1 for d in probe_diags]
    assert probe_lines == [expected_line], f"expected error only on line {expected_line}, got {probe_diags}"
    assert "close_lane" in probe_diags[0].get("message", ""), probe_diags[0]


# ---------------------------------------------------------------------------
# Capability table parity (docs/mux.md <-> mux_shared)
# ---------------------------------------------------------------------------

def test_capabilities_enum_matches_docs_mux_table_row_by_row() -> None:
    rows = _parse_docs_capability_table()
    enum_members = list(Capability)
    assert len(rows) == len(enum_members), (
        f"docs/mux.md has {len(rows)} capability rows, Capability enum has {len(enum_members)}"
    )

    for row, cap in zip(rows, enum_members):
        flag_match = re.fullmatch(r"`([a-z0-9-]+)`", row["flag_cell"])
        assert flag_match is not None, f"Flag column must be backtick-wrapped kebab-case, got {row['flag_cell']!r}"
        assert cap.flag == flag_match.group(1), f"flag mismatch: docs={flag_match.group(1)!r} code={cap.flag!r}"
        assert row["capability"].startswith(cap.row), (
            f"Capability.{cap.name}.row ({cap.row!r}) does not match docs cell ({row['capability']!r})"
        )
        assert cap.gap.strip(), f"Capability.{cap.name}.gap must be non-empty"


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_backend_capabilities_match_docs_mux_yes_no_cells(backend: str) -> None:
    rows = _parse_docs_capability_table()
    by_flag = {cap.flag: cap for cap in Capability}

    expected_caps: set[Capability] = set()
    for row in rows:
        flag = row["flag_cell"].strip("`")
        cap = by_flag[flag]
        cell = row[backend]
        match = re.match(r"^(yes|no)(?:$|[:\s(])", cell)
        assert match is not None, f"docs/mux.md {backend!r} cell for {flag!r} must start with 'yes' or 'no': {cell!r}"
        doc_has = match.group(1) == "yes"
        assert has_capability(backend, cap) is doc_has, (
            f"disagreement on {backend}/{flag}: docs says {doc_has}, has_capability says {has_capability(backend, cap)}"
        )
        if doc_has:
            expected_caps.add(cap)

    assert CAPABILITIES[backend] == frozenset(expected_caps)
    assert backend_capabilities(backend) == frozenset(expected_caps)


@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_all_tool_backends_expose_matching_capabilities(backend: str) -> None:
    expected = CAPABILITIES[backend]
    assert lane_backend.named(backend).capabilities == expected

    job_provider = (herdr_job if backend == "herdr" else rex_job).job_core().provider
    assert job_provider.capabilities == expected

    herdr_service_mod = _load_script_module("_conformance_herdr_service", ROOT / "tools/mux/bin/herdr-service")
    service_provider = (herdr_service_mod.CORE if backend == "herdr" else rex_service.CORE).provider
    assert service_provider.capabilities == expected


@pytest.mark.parametrize("backend", BACKEND_NAMES)
@pytest.mark.parametrize("cap", list(Capability), ids=lambda c: c.flag)
def test_require_capability_exits_69_with_gap_text_when_missing(backend: str, cap: Capability) -> None:
    out, err = io.StringIO(), io.StringIO()
    if has_capability(backend, cap):
        with redirect_stdout(out), redirect_stderr(err):
            result = require_capability(backend, cap, "mux-test sub", prog="mux-test")
        assert result is None
        assert out.getvalue() == ""
        assert err.getvalue() == ""
    else:
        with redirect_stdout(out), redirect_stderr(err), pytest.raises(SystemExit) as raised:
            require_capability(backend, cap, "mux-test sub", prog="mux-test")
        assert raised.value.code == EX_UNAVAILABLE == 69
        assert out.getvalue() == ""
        stderr = err.getvalue()
        expected_gap = capability_gap(backend, cap, "mux-test sub")
        assert expected_gap in stderr
        assert f"mux-test: {expected_gap}" in stderr
        assert cap.flag in stderr
        assert cap.gap in stderr
        assert BACKEND_LABELS[backend] in stderr
        assert "docs/mux.md" in stderr
        assert "nothing was changed (not a lane result)" in stderr


def test_unknown_backend_raises_key_error_on_capability_lookup() -> None:
    with pytest.raises(KeyError):
        backend_capabilities("tmux")
    with pytest.raises(KeyError):
        has_capability("tmux", Capability.PANE_STATE_HOOK)


# ---------------------------------------------------------------------------
# Seams and dispatcher alignment
# ---------------------------------------------------------------------------

def test_seams_align_with_dispatch_tools_and_record_dirs() -> None:
    assert set(SEAMS) == {"lane", "mux-job", "mux-service", "mux-layout"}
    for tool, per_backend in SEAMS.items():
        assert tool in dispatch_core.TOOLS, f"seam tool {tool!r} missing from mux_dispatch.core.TOOLS"
        assert set(per_backend) == set(BACKEND_NAMES)
        if tool in dispatch_core.RECORD_DIRS:
            for backend in BACKEND_NAMES:
                assert per_backend[backend].records == dispatch_core.RECORD_DIRS[tool][backend]


@pytest.mark.parametrize("tool", sorted(SEAMS))
@pytest.mark.parametrize("backend", BACKEND_NAMES)
def test_seam_env_isolates_backend_and_sets_cli_vars(tool: str, backend: str, tmp_path: Path) -> None:
    other = next(b for b in BACKEND_NAMES if b != backend)
    bin_dir = tmp_path / "fakes"
    cmd_dir = tmp_path / "commands"
    base_path = gate_python.system_path()
    base_env: dict[str, str] = {"PATH": base_path, "KEEP_ME": "yes"}
    for var in seam(tool, other).pane_env:
        base_env[var] = "stale-other-pane"

    built = seam_env(tool, backend, bin_dir, base_env, commands_dir=cmd_dir)
    assert built[SELECT_ENV] == backend
    assert built["KEEP_ME"] == "yes"
    path_parts = built["PATH"].split(os.pathsep)
    assert path_parts[:2] == [str(bin_dir), str(cmd_dir)]
    assert path_parts[2:] == base_path.split(os.pathsep)
    for var in seam(tool, other).pane_env:
        assert var not in built, f"seam_env({tool!r}, {backend!r}) left other backend pane var {var!r}"
    spec = seam(tool, backend)
    for var in spec.cli_env:
        assert built[var] == str(bin_dir / spec.cli)
