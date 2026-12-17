#!/usr/bin/env python3
"""The lane engine in process against the in-memory fake provider (tests/fakes/fake_provider.py's FakeProvider, a
mux_provider.LaneProvider), standing in for each backend in turn: one generic suite for what `lane` does on either
(#211, 10d). The engine reaches its multiplexer only through the lane provider backend.named() hands out, so the fake
installed there drives every call; nothing runs a multiplexer CLI.

The real providers (mux_lane/backend_rex.py's RexBackend, backend_herdr.py's HerdrBackend) are held to the same
interface by check_lane_types.py and the provider contract suite; the subprocess fakes stay for those and for the
mirrored lane suites until their scenarios move here.
"""
from __future__ import annotations

import contextlib
import io
import json
import sys
import time
import unittest.mock as mock
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

import fake_rex_hygiene as hygiene
import mux_shared
from fake_provider import FakeProvider
from gate_python import system_path
from test_lane_core import lane_module, no_auto_prune

PANE_ENV = {"rex": "REX_BLOCK", "herdr": "HERDR_PANE_ID"}


class Engine:
    """The lane engine on one backend name with the fake provider as that backend: its modules, the fake, the state
    directory, and run() for one `lane` command line in process."""

    def __init__(self, name: str, base: Path, monkeypatch: pytest.MonkeyPatch) -> None:
        self.name, self.base = name, base
        self.cli = lane_module("cli")
        self.modules = {key.split(".", 1)[1]: module for key, module in sys.modules.items()
                        if key.startswith("mux_lane.")}
        events = self.modules["events"]
        self.fake = FakeProvider(capabilities=mux_shared.CAPABILITIES[name], error=events.provider_error)
        self.fake.name, self.fake.label = name, mux_shared.BACKEND_LABELS[name]
        self.fake.pane_env = PANE_ENV[name]  # the backend's own variable for the caller's pane
        if name == "rex":  # a pane ID names its multiplexer (backend.pane_backend): a Rex block's form
            self.fake.pane_format = "block:{serial:02d}"
        self.fake.own = self.fake.add_pane("coordinator")
        for variables in mux_shared.SEAMS["lane"].values():
            for variable in variables.pane_env:
                monkeypatch.delenv(variable, raising=False)
        for variable in ("REX_SESSION", "MUX_BACKEND", "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID",
                         "ANTIGRAVITY_CONVERSATION_ID", "LANE_SUB", "LOOMATIC_LANE", "LANE_MAX_DEPTH"):
            monkeypatch.delenv(variable, raising=False)  # the workstation's lane settings
        # start's load check and status read lane-heavy's report in process: the slots of this test's home, never
        # the machine's /tmp/lane-heavy-<uid> (heavy_guard fails a test that reads it).
        monkeypatch.setenv("LANE_HEAVY_DIR", str(base / "home" / "lane-heavy"))
        monkeypatch.setenv(PANE_ENV[name], self.fake.own)
        monkeypatch.setenv("XDG_STATE_HOME", str(base / "state"))
        monkeypatch.setenv("XDG_CONFIG_HOME", str(base / "config"))  # never the user's mux/config.toml
        monkeypatch.setenv("HOME", str(base / "home"))
        (base / "home").mkdir()
        # The harness's own CLI, for start's login check (its pane runs nothing: the fake starts no program).
        bin_dir = base / "bin"
        bin_dir.mkdir()
        (bin_dir / "claude").write_text('#!/bin/sh\necho \'{"loggedIn": true, "authMethod": "claude.ai"}\'\n')
        (bin_dir / "claude").chmod(0o755)
        monkeypatch.setenv("PATH", system_path(bin_dir))
        ctx = self.modules["ctx"]
        monkeypatch.setattr(ctx, "LAUNCHER_BACKEND", name)
        monkeypatch.setattr(ctx, "TOOL", "lane")
        monkeypatch.setitem(self.modules["backend"]._INSTANCES, name, self.fake)

    @property
    def state(self) -> Any:
        return self.modules["state"]

    def lane(self, lane: str, *, agent: str = "idle", **fields: Any) -> str:
        """A started lane: its pane on the fake (its agent `agent`) and its start record, as `start` leaves them."""
        pane = self.fake.add_lane(lane, agent=agent, **fields)
        result = self.base / f"result-{lane}.md"
        record = {"pane_id": pane, "tab_id": f"tab-{pane}", "workspace_id": "ws1", "kind": "claude",
                  "cwd": str(self.base), "coordinator": self.fake.own, "started": time.time(),
                  "generation": f"gen-{lane}", "result_file": str(result),
                  **({"backend": self.name} if self.name != "herdr" else {})}
        path = self.state.state_path(lane, ".lane")
        path.parent.mkdir(parents=True, exist_ok=True)
        self.state.write_json(path, record)
        return pane

    def result(self, lane: str) -> Path:
        return self.base / f"result-{lane}.md"

    def run(self, *argv: str) -> tuple[int, str, str]:
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "argv", ["lane", *argv]), contextlib.redirect_stdout(out), \
                contextlib.redirect_stderr(err):
            code = self.cli.main()
        return code, out.getvalue(), err.getvalue()


@pytest.fixture(scope="module", autouse=True)
def _hygiene() -> Iterator[None]:
    hygiene.install()
    with no_auto_prune():
        yield


@pytest.fixture(params=mux_shared.BACKEND_NAMES)
def engine(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Engine]:
    base = hygiene.mkdtemp("lane generic ")
    try:
        yield Engine(request.param, base, monkeypatch)
    finally:
        import shutil

        shutil.rmtree(base, ignore_errors=True)


# start --------------------------------------------------------------------------------------------------------

def test_start_opens_the_lanes_pane_starts_its_agent_and_records_its_backend(engine: Engine) -> None:
    work = engine.base / "work"
    work.mkdir()
    code, out, err = engine.run("start", "lane-s", "--kind", "claude", "--cwd", str(work), "--workspace", "work")
    assert code == 0, (out, err)
    calls = [call for call in engine.fake.calls if call[0] in ("resolve_workspace", "open_lane", "start_agent")]
    pane = engine.fake.named_agent("lane-s")
    assert pane is not None and calls == [("resolve_workspace", "work"), ("open_lane", "lane-s", "ws1"),
                                          ("start_agent", "lane-s", "claude", pane)]
    assert f"started lane-s: tab tab-{pane}, pane {pane}, claude in {work.resolve()}" in out  # resolved, as start prints it (/private/var on macOS)
    record = engine.state.start_record("lane-s")
    assert (record["pane_id"], record["workspace_id"], record.get("backend")) == (
        pane, "ws1", None if engine.name == "herdr" else engine.name)
    assert engine.fake.table[pane].kind == "claude" and engine.fake.table[pane].argv[0] == "claude"


def test_start_on_a_startup_dialog_exits_3_and_keeps_the_lane_to_read_it(engine: Engine) -> None:
    work = engine.base / "work"
    work.mkdir()
    real = engine.fake.add_pane

    def blocked(label: str, workspace: str = "ws1", **fields: Any) -> str:  # its harness stops on a dialog
        return real(label, workspace, **{"agent": "blocked", "note": "trust?", **fields})
    engine.fake.add_pane = blocked  # type: ignore[method-assign]
    code, out, err = engine.run("start", "lane-s", "--kind", "claude", "--cwd", str(work), "--workspace", "ws1")
    assert code == 3, (out, err)
    pane = engine.fake.named_agent("lane-s")
    read = "herdr agent read lane-s --source recent-unwrapped" if engine.name == "herdr" else "lane read lane-s"
    assert f"lane start: lane-s ({pane}) stopped on a dialog at startup: read it in full with {read}" in err
    assert pane in engine.fake.table and engine.state.start_record("lane-s")["pane_id"] == pane


# send ---------------------------------------------------------------------------------------------------------

def test_send_submits_the_prompt_to_the_lanes_agent_and_records_it(engine: Engine) -> None:
    pane = engine.lane("lane-a")
    code, out, err = engine.run("send", "lane-a", "do the task", "--no-wait")
    assert code == 0, (out, err)
    assert engine.fake.table[pane].prompts == ["do the task"]
    assert ("submit", "lane-a") in engine.fake.calls
    marker = json.loads(engine.state.state_path("lane-a", ".sent").read_text())
    assert marker["time"] > 0


def test_send_to_an_agent_on_a_dialog_sends_nothing(engine: Engine) -> None:
    pane = engine.lane("lane-a", agent="blocked", note="trust this folder?")
    code, out, err = engine.run("send", "lane-a", "do the task", "--no-wait")
    assert code == 1, (out, err)
    assert f"{engine.fake.label} lane lane-a is waiting on a dialog, nothing was sent." in err
    assert engine.fake.table[pane].prompts == []


def test_send_to_a_gone_lane_fails_naming_it(engine: Engine) -> None:
    pane = engine.lane("lane-a")
    engine.fake.vanish(pane)
    code, out, err = engine.run("send", "lane-a", "do the task", "--no-wait")
    assert code != 0, (out, err)
    assert "agent_not_found" in out + err


# wait, watch and result ---------------------------------------------------------------------------------------

def test_wait_ends_with_the_result_once_the_agent_settles(engine: Engine) -> None:
    pane = engine.lane("lane-a", agent="working")
    engine.fake.table[pane].steps = ["idle"]
    result = engine.result("lane-a")
    result.write_text("Done.\nRESULT: done\n")
    code, out, err = engine.run("wait", "lane-a", "--foreground", "--until-file", str(result), "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert out.startswith(f"{engine.fake.label} lane lane-a: {result} ends with 'RESULT: done'. The lane is idle."), out
    assert ("wait_state", "lane-a", ("idle", "done", "blocked", "unknown")) in engine.fake.calls
    code, out, err = engine.run("result", "lane-a")
    assert code == 0, (out, err)
    assert "RESULT: done" in out


def test_wait_on_a_blocked_agent_ends_with_its_dialog(engine: Engine) -> None:
    engine.lane("lane-a", agent="blocked", note="allow edits?")
    code, out, err = engine.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert out.startswith(f"{engine.fake.label} lane lane-a settled: blocked. The dialog says: 'allow edits?'."), out


@pytest.mark.parametrize("streams", [True, False], ids=["events", "polling"])
def test_watch_ends_on_the_first_lane_with_a_result_and_re_arms_the_rest(engine: Engine, streams: bool) -> None:
    from mux_provider import Event

    first, second = engine.lane("lane-a", agent="idle"), engine.lane("lane-b", agent="working")
    engine.result("lane-a").write_text("RESULT: done\n")
    engine.fake.streams = streams  # without the provider's event stream the watch polls
    engine.fake.pending.append(Event("state", {first}, state="idle"))
    code, out, err = engine.run("watch", "lane-a", "lane-b", "--timeout-min", "0.05", "--foreground")
    assert code == 0, (out, err)
    assert "lane-a: result 'RESULT: done' (lane idle): lane result lane-a" in out
    assert "Re-arm: lane watch lane-b --timeout-min 0.05" in out
    opened = [call for call in engine.fake.calls if call[0] == "events"]
    assert opened == ([("events", (first, second))] if streams else [])


# read and status ----------------------------------------------------------------------------------------------

def test_read_prints_the_lanes_screen(engine: Engine) -> None:
    engine.lane("lane-a", screen="first line\nsecond line\nlast line\n")
    code, out, err = engine.run("read", "lane-a", "--lines", "2")
    assert code == 0, (out, err)
    assert "second line" in out and "last line" in out and "first line" not in out


def test_status_lists_the_lane_in_its_agents_state(engine: Engine) -> None:
    engine.lane("lane-a", agent="working")
    code, out, err = engine.run("status", "--json")
    assert code == 0, (out, err)
    rows = {row["lane"]: row for row in json.loads(out)}
    assert rows["lane-a"]["state"] == "working"


# close --------------------------------------------------------------------------------------------------------

def test_close_closes_the_lanes_pane_and_its_record(engine: Engine) -> None:
    pane = engine.lane("lane-a")
    engine.result("lane-a").write_text("RESULT: done\n")
    code, out, err = engine.run("close", "lane-a")
    assert code == 0, (out, err)
    assert out.strip() == f"lane-a: pane {pane} closed and released"
    assert pane not in engine.fake.table
    assert ("close_lane", pane) in engine.fake.calls
    assert engine.state.start_record("lane-a") is None


# checkpoint ---------------------------------------------------------------------------------------------------

def test_a_checkpoint_outside_a_known_pane_names_the_providers_pane_variable(
        engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """The refusal names the variable the lane's provider reads for the caller's pane (its pane_env), whatever the
    backend's name."""
    engine.fake.pane_env = "FAKE_PANE_ID"
    engine.fake.own = None  # own_pane fails: the caller's pane is none the provider knows
    monkeypatch.setenv("FAKE_PANE_ID", "p-unknown")
    code, out, err = engine.run("checkpoint", "progress")
    label = engine.fake.label
    assert code == 1 and f"not run from a {label} pane this machine's {label} knows (FAKE_PANE_ID=p-unknown)" in err, (
        out, err)


# moved from test_mux_conformance_lane.py (#211), once for every backend name -----------------------------------

def test_send_foreground_submits_and_waits_for_the_agent_to_settle(engine: Engine) -> None:
    """send --foreground: the submit, then the wait on the recorded result file in the same command, ended by the
    agent's answer (here: idle with a fresh RESULT line, as the fake agent of the subprocess suites answered)."""
    pane = engine.lane("lane-a")
    looked = engine.fake.look

    def answers(lane: str, **kwargs: Any) -> Any:  # the agent finished after the prompt was sent
        if engine.fake.table[pane].agent != "idle":
            time.sleep(0.02)
            engine.result("lane-a").write_text("answered\nRESULT: done\n")
            engine.fake.table[pane].agent = "idle"
        return looked(lane, **kwargs)

    engine.fake.look = answers  # type: ignore[method-assign]
    code, out, err = engine.run("send", "lane-a", "quick prompt", "--foreground", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert engine.fake.table[pane].prompts == ["quick prompt"]
    assert out.startswith(f"{engine.fake.label} lane lane-a: {engine.result('lane-a')} ends with 'RESULT: done'."), out
    assert [call[0] for call in engine.fake.calls if call[0] in ("submit", "look")][:2] == ["submit", "look"]


def test_status_names_each_lanes_pane_and_kind_and_lists_none_once_closed(engine: Engine) -> None:
    pane = engine.lane("lane-a", agent="working")
    code, out, err = engine.run("status", "--json")
    assert code == 0, (out, err)
    [row] = json.loads(out)
    assert (row["lane"], row["pane_id"], row["kind"]) == ("lane-a", pane, "claude")
    engine.fake.table[pane].agent = "idle"  # settled, its result there: a close needs no --force
    engine.result("lane-a").write_text("RESULT: done\n")
    assert engine.run("close", "lane-a")[0] == 0
    code, out, err = engine.run("status", "--json")
    assert (code, json.loads(out)) == (0, [])


def test_the_result_of_a_named_file_is_shown(engine: Engine) -> None:
    engine.lane("lane-a")
    other = engine.base / "gamma-result.md"
    other.write_text("completed cleanly\nRESULT: done\n")
    code, out, err = engine.run("result", "lane-a", "--file", str(other))
    assert code == 0, (out, err)
    assert "completed cleanly" in out and "RESULT: done" in out


def test_a_duplicate_start_and_a_close_of_an_unknown_lane_are_refused(engine: Engine) -> None:
    work = engine.base / "work"
    work.mkdir()
    assert engine.run("start", "dup", "--kind", "claude", "--cwd", str(work), "--workspace", "ws1")[0] == 0
    opened = [call for call in engine.fake.calls if call[0] == "open_lane"]
    code, out, err = engine.run("start", "dup", "--kind", "claude", "--cwd", str(work), "--workspace", "ws1")
    assert code != 0 and "a lane named dup is already recorded" in err, (out, err)  # its record: before any check
    assert [call for call in engine.fake.calls if call[0] == "open_lane"] == opened  # nothing opened again
    code, out, err = engine.run("close", "no-such-lane")
    assert code != 0, (out, err)
