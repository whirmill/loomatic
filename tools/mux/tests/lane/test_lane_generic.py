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
        record = {"pane_id": pane, "tab_id": f"tab-{pane}", "workspace_id": "ws1", "kind": "claude",
                  "cwd": str(self.base), "coordinator": self.fake.own, "started": time.time(),
                  "generation": f"gen-{lane}", **({"backend": self.name} if self.name != "herdr" else {})}
        path = self.state.state_path(lane, ".lane")
        path.parent.mkdir(parents=True, exist_ok=True)
        self.state.write_json(path, record)
        return pane

    def result(self, lane: str) -> Path:
        return self.base / f"result-{lane}.md"

    def assign(self, lane: str, path: Path | None = None) -> Path:
        """The lane's assignment record with `path` (default result-<lane>.md) as its result file, as a `send
        --new-result` or `--brief` before leaves it (no command names a path since #234 B9), keyed to the pane identity
        its start record now names, as `start` records it (a watch or status reads the record with no provider call):
        its result file."""
        store = self.modules["assignments"]
        where = store.instance_of(self.fake, self.fake.named_agent(lane))
        self.state.update_record(self.state.state_path(lane, ".lane"), lambda data: data.update(
            server=where.server, instance=where.instance))
        path = path or self.result(lane)
        store.begin(store.lane_meta(lane), where, lane, rotating=True, result_path=str(path))
        return path

    def bare(self, name: str, *, agent: str = "idle") -> str:
        """A bare agent named `name` (a hand-opened pane, no start record): its pane. A send names it to take
        --new-result, which needs a name, not a pane ID."""
        return self.fake.add_pane("editor", agent=agent, agent_name=name)

    def run(self, *argv: str) -> tuple[int, str, str]:
        """One command line: (exit status, stdout, stderr); a usage error's exit 2 (argparse) included."""
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "argv", ["lane", *argv]), contextlib.redirect_stdout(out), \
                contextlib.redirect_stderr(err):
            try:
                code = self.cli.main()
            except SystemExit as stop:
                code = stop.code if isinstance(stop.code, int) else 1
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
    record, _ = assignment(engine, pane, "lane-a")  # #234 B5: the assignment record, no send marker beside it
    assert record is not None and record["sent"] > 0
    assert not engine.state.state_path("lane-a", ".sent").exists()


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
    result = engine.assign("lane-a")
    result.write_text("Done.\nRESULT: done\n")
    code, out, err = engine.run("wait", "lane-a", "--foreground", "--timeout-min", "0.05")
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
    engine.assign("lane-a").write_text("RESULT: done\n")
    engine.assign("lane-b")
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
    """send --foreground: the submit, then the wait on the assignment's result file in the same command (an addendum
    keeps it), ended by the agent's answer (here: idle with a RESULT line, as the fake agent of the subprocess suites
    answered)."""
    pane = engine.lane("lane-a")
    engine.assign("lane-a")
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


# send's assignment record (stage 13 B3, #234) -------------------------------------------------------------------
# On a hand-opened pane (a bare pane: no start record) unless a lane's own flag needs a lane.

def assignment(engine: Engine, pane: str, lane: str | None = None) -> tuple[dict | None, Path]:
    """The current assignment record of the pane `pane` (a bare pane's, or lane `lane`'s) and its directory."""
    store = engine.modules["assignments"]
    where = store.instance_of(engine.fake, pane)
    assert where is not None
    directory = store.lane_meta(lane) if lane else store.pane_meta(where)
    return store.current(directory, where), directory


def test_plain_send_to_a_bare_pane_records_its_assignment(engine: Engine) -> None:
    """A plain send to a pane with no start record writes its assignment record, keyed to the provider, its server and
    the pane instance, with this send's ID and time; plain contact again keeps that assignment."""
    pane = engine.fake.add_pane("editor", agent="idle")
    before = time.time()
    code, out, err = engine.run("send", pane, "hello", "--no-wait")
    assert code == 0, (out, err)
    assert engine.fake.table[pane].prompts == ["hello"]
    record, directory = assignment(engine, pane)
    assert record is not None, "no assignment record for the bare pane"
    assert directory.parent == engine.base / "state" / "lane" / ".pane"
    assert (record["target"], record["provider"], record["server"], record["pane"]) == (
        pane, engine.name, "fake:server-1", pane)
    assert record["instance"] == f"fake-{engine.fake.table[pane].instance}"
    assert record["send_id"] and record["result_path"] is None
    assert before <= record["sent"] <= time.time() and record["submitted"] == "working"
    assert engine.state.start_record(pane) is None  # still a bare pane
    engine.fake.table[pane].agent = "idle"
    assert engine.run("send", pane, "hello again", "--no-wait")[0] == 0
    again, _ = assignment(engine, pane)
    assert again is not None and again["send_id"] == record["send_id"] and again["sent"] >= record["sent"]


def test_a_send_with_a_fresh_result_file_rotates(engine: Engine) -> None:
    """A send with a new result path (--new-result, on a lane or on a bare agent by its name) is a new assignment: a
    new send ID and path, both digests and the failure cleared, every caller's cursor dropped."""
    store = engine.modules["assignments"]
    pane = engine.bare("bare-a")
    assert engine.run("send", "bare-a", "task 1", "--no-wait", "--new-result")[0] == 0
    first, directory = assignment(engine, pane)
    assert first is not None and Path(first["result_path"]).parent == engine.base / "state" / "lane" / "bare-a"
    where = store.instance_of(engine.fake, pane)
    store.update(directory, where, lambda record: record.update(announced="a1", delivered="d1", failure={"q": 1}))
    store.write_cursor(directory, "block:01", first["send_id"], checkpoint=2)
    code, out, err = engine.run("send", "bare-a", "task 2", "--no-wait", "--new-result")
    assert code == 0, (out, err)
    second, _ = assignment(engine, pane)
    assert second is not None and second["send_id"] != first["send_id"]
    assert second["result_path"] != first["result_path"]
    assert (second["announced"], second["delivered"], second["failure"]) == (None, None, None)
    assert list(directory.glob("cursor-*")) == []
    lane_pane = engine.lane("lane-a")
    assert engine.run("send", "lane-a", "task 1", "--no-wait")[0] == 0
    lane_first, lane_dir = assignment(engine, lane_pane, "lane-a")
    assert lane_first is not None and lane_dir == engine.base / "state" / "lane" / "lane-a" / ".meta"
    engine.fake.table[lane_pane].agent = "idle"
    code, out, err = engine.run("send", "lane-a", "task 2", "--no-wait", "--new-result")
    assert code == 0, (out, err)
    lane_second, _ = assignment(engine, lane_pane, "lane-a")
    assert lane_second is not None and lane_second["send_id"] != lane_first["send_id"]
    assert Path(lane_second["result_path"]).parent == engine.base / "state" / "lane" / "lane-a"
    assert Path(lane_second["result_path"]).name.startswith("result-")


def test_brief_is_consumed_once(engine: Engine) -> None:
    """send --brief starts the brief's assignment once: a second --brief to the same assignment is refused (exit 2)
    and sends nothing, the record unchanged."""
    pane = engine.lane("lane-a")
    brief = engine.base / "brief.md"
    brief.write_text("# Assignment\n")
    result = engine.base / "state" / "lane" / "lane-a" / "result-brief.md"
    engine.state.update_record(engine.state.state_path("lane-a", ".lane"), lambda data: data.update(
        brief=str(brief), brief_result=str(result)))
    code, out, err = engine.run("send", "lane-a", "--brief", "--no-wait")
    assert code == 0, (out, err)
    first, _ = assignment(engine, pane, "lane-a")
    assert first is not None and first["result_path"] == str(result)
    assert len(engine.fake.table[pane].prompts) == 1
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("send", "lane-a", "--brief", "--no-wait")
    assert code == 2, (out, err)
    assert f"--brief: the brief was sent already (send {first['send_id']}, result {result})" in err
    assert len(engine.fake.table[pane].prompts) == 1
    assert assignment(engine, pane, "lane-a")[0] == first


def test_a_brief_whose_result_file_is_there_is_refused_before_any_record(engine: Engine) -> None:
    """#234 B3 review: a brief never answers a task sent before records existed: with no assignment record yet, a
    --brief whose result file is already there is refused (exit 2), nothing sent or recorded."""
    pane = engine.lane("lane-a")
    brief = engine.base / "brief.md"
    brief.write_text("# Assignment\n")
    result = engine.base / "state" / "lane" / "lane-a" / "result-brief.md"
    result.parent.mkdir(parents=True, exist_ok=True)
    result.write_text("old\nRESULT: done\n")
    engine.state.update_record(engine.state.state_path("lane-a", ".lane"), lambda data: data.update(
        brief=str(brief), brief_result=str(result)))
    assert assignment(engine, pane, "lane-a")[0] is None
    code, out, err = engine.run("send", "lane-a", "--brief", "--no-wait")
    assert code == 2, (out, err)
    assert f"{result} is already used" in err
    assert engine.fake.table[pane].prompts == []
    assert assignment(engine, pane, "lane-a")[0] is None


def test_an_already_used_result_path_is_refused(engine: Engine) -> None:
    """A new assignment never takes a result path used before (its file there: the old content would read as this
    send's result): a brief naming one is refused (exit 2) before anything is sent or recorded, the current assignment
    kept (--new-result allocates a path never given out, so only a brief can name one)."""
    pane = engine.lane("lane-a")
    assert engine.run("send", "lane-a", "task 1", "--no-wait", "--new-result")[0] == 0
    first, _ = assignment(engine, pane, "lane-a")
    assert first is not None
    used = Path(first["result_path"])
    used.write_text("old\nRESULT: done\n")  # the lane's result
    engine.fake.table[pane].agent = "idle"
    assert engine.run("send", "lane-a", "task 2", "--no-wait", "--new-result")[0] == 0
    current, _ = assignment(engine, pane, "lane-a")
    assert current is not None and current["result_path"] != str(used)
    brief = engine.base / "brief.md"
    brief.write_text("# Assignment\n")
    engine.state.update_record(engine.state.state_path("lane-a", ".lane"), lambda data: data.update(
        brief=str(brief), brief_result=str(used)))
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("send", "lane-a", "--brief", "--no-wait")
    assert code == 2, (out, err)
    assert f"{used} is already used" in err and "send --new-result" in err
    assert [prompt.split("\n\n")[0] for prompt in engine.fake.table[pane].prompts] == ["task 1", "task 2"]
    assert assignment(engine, pane, "lane-a")[0] == current


def test_an_addendum_keeps_the_assignment(engine: Engine) -> None:
    """Plain contact (an addendum; its result file written meanwhile included) keeps the assignment: its send ID, path,
    digests and cursors."""
    store = engine.modules["assignments"]
    pane = engine.bare("bare-a")
    assert engine.run("send", "bare-a", "task", "--no-wait", "--new-result")[0] == 0
    first, directory = assignment(engine, pane)
    assert first is not None
    path = Path(first["result_path"])
    where = store.instance_of(engine.fake, pane)
    store.update(directory, where, lambda record: record.update(announced="a1", delivered="d1"))
    store.write_cursor(directory, "block:01", first["send_id"], checkpoint=3)
    path.write_text("partial\n")
    for _ in range(2):
        engine.fake.table[pane].agent = "idle"
        code, out, err = engine.run("send", "bare-a", "also this", "--no-wait")
        assert code == 0, (out, err)
        kept, _ = assignment(engine, pane)
        assert kept is not None
        assert (kept["send_id"], kept["result_path"], kept["announced"], kept["delivered"]) == (
            first["send_id"], str(path), "a1", "d1")
        assert kept["sent"] >= first["sent"]
        assert store.read_cursor(directory, "block:01", first["send_id"])["checkpoint"] == 3
    assert engine.fake.table[pane].prompts[1:] == ["also this", "also this"]


def test_an_unsent_prompt_keeps_the_prior_assignment(engine: Engine) -> None:
    """The snapshot is written before the submission; a prompt that was definitely not sent (a dialog in the way)
    puts the prior assignment back: its send, path and cursors intact."""
    store = engine.modules["assignments"]
    pane = engine.bare("bare-a")
    assert engine.run("send", "bare-a", "task 1", "--no-wait", "--new-result")[0] == 0
    first, directory = assignment(engine, pane)
    assert first is not None
    store.write_cursor(directory, "block:01", first["send_id"], checkpoint=1)
    engine.fake.table[pane].agent = "blocked"
    engine.fake.table[pane].note = "trust this folder?"
    seen: list[dict | None] = []
    submit = engine.fake.submit

    def watched(lane: str, text: str) -> Any:
        seen.append(assignment(engine, pane)[0])
        return submit(lane, text)

    engine.fake.submit = watched  # type: ignore[method-assign]
    code, out, err = engine.run("send", "bare-a", "task 2", "--no-wait", "--new-result")
    assert code == 1 and "nothing was sent" in err, (out, err)
    snapshots = [record for record in seen if record]
    assert len(snapshots) == 1 and snapshots[0]["send_id"] != first["send_id"]  # the snapshot came first
    assert snapshots[0]["result_path"] not in (None, first["result_path"])
    kept, _ = assignment(engine, pane)
    assert kept is not None
    assert {key: kept[key] for key in ("send_id", "result_path", "sent", "submitted")} == {
        key: first[key] for key in ("send_id", "result_path", "sent", "submitted")}
    assert store.read_cursor(directory, "block:01", first["send_id"])["checkpoint"] == 1


def test_an_unconfirmed_submission_is_reported_and_never_retried(engine: Engine) -> None:
    """A submission that showed nothing (it may have gone in) keeps the new assignment, marked unconfirmed, says so,
    and is submitted once."""
    pane = engine.fake.add_pane("editor", agent="idle")
    submit = engine.fake.submit

    def unconfirmed(lane: str, text: str) -> Any:
        submit(lane, text)
        return None, " The submission showed no activity (timeout); it may still have been delivered.", "unconfirmed"

    engine.fake.submit = unconfirmed  # type: ignore[method-assign]
    code, out, err = engine.run("send", pane, "task", "--no-wait")
    assert code == 0, (out, err)
    assert "it may still have been delivered" in out
    assert [call for call in engine.fake.calls if call[0] == "submit"] == [("submit", pane)]
    record, _ = assignment(engine, pane)
    assert record is not None and record["send_id"] and record["submitted"] == "unconfirmed"


def test_a_submission_failing_once_input_may_have_entered_keeps_the_new_assignment(engine: Engine) -> None:
    """#234 B3 review: a provider error once the prompt may have gone in (the failure with `unconfirmed`) never puts the
    prior assignment back: the new one stays, marked unconfirmed, its earlier cursors gone; the failure is reported and
    the prompt submitted once."""
    store = engine.modules["assignments"]
    pane = engine.bare("bare-a")
    assert engine.run("send", "bare-a", "task 1", "--no-wait", "--new-result")[0] == 0
    first, directory = assignment(engine, pane)
    assert first is not None
    store.write_cursor(directory, "block:01", first["send_id"], checkpoint=1)
    engine.fake.table[pane].agent = "idle"
    submit = engine.fake.submit

    def failed_late(lane: str, text: str) -> Any:
        submit(lane, text)
        return ("lane: the prompt failed (unresponsive) once its text was going in; it may still have been delivered",
                "", "unconfirmed")

    engine.fake.submit = failed_late  # type: ignore[method-assign]
    code, out, err = engine.run("send", "bare-a", "task 2", "--no-wait", "--new-result")
    assert code == 1 and "it may still have been delivered" in err, (out, err)
    record, _ = assignment(engine, pane)
    assert record is not None and record["submitted"] == "unconfirmed"
    assert record["result_path"] not in (None, first["result_path"])
    assert record["send_id"] != first["send_id"]
    assert store.read_cursor(directory, "block:01", first["send_id"]) == {}
    assert [prompt.split("\n\n")[0] for prompt in engine.fake.table[pane].prompts] == ["task 1", "task 2"]


def test_a_send_whose_pane_instance_the_provider_cannot_tell_is_refused(engine: Engine) -> None:
    """Fail closed (#234 B5, the coordinator's decision; B3 sent without a record): a provider error from server_id or
    pane_instance does not fail a start (its record keeps no identity), but a send to that lane or to a bare pane is
    refused before anything is typed (exit 1), naming the reason and the fix, with no assignment record: a wait without
    one could take an old result file ending with RESULT: as this send's."""
    store = engine.modules["assignments"]
    lane_error = engine.modules["errors"].LaneError
    work = engine.base / "work"
    work.mkdir()
    for n, failing in enumerate(("server_id", "pane_instance")):
        def refuse(*_: object, failing: str = failing) -> Any:
            raise lane_error(f"cannot tell ({failing})")

        with mock.patch.object(engine.fake, failing, side_effect=refuse):
            lane = f"lane-{n}"
            code, out, err = engine.run("start", lane, "--kind", "claude", "--cwd", str(work), "--workspace", "ws1")
            assert code == 0, (failing, out, err)
            record = engine.state.start_record(lane)
            assert "server" not in record and "instance" not in record, (failing, record)
            pane = engine.fake.named_agent(lane)
            assert pane is not None
            engine.fake.table[pane].agent = "idle"
            before = list(engine.fake.table[pane].prompts)
            code, out, err = engine.run("send", lane, "task", "--no-wait")
            assert code == 1, (failing, out, err)
            assert engine.fake.table[pane].prompts == before, failing  # nothing typed into the pane
            assert ("submit", lane) not in engine.fake.calls, failing
            assert (f"lane {lane}: refused: its assignment record cannot be kept (cannot tell ({failing})), so a wait "
                    "could not tell its result from an older one; nothing was sent.") in err, (failing, err)
            assert "send again once it names the pane's instance" in err, err
            assert not (store.lane_meta(lane) / store.RECORD).exists()
            assert (f"send refused: no assignment record: cannot tell ({failing})"
                    in engine.state.state_path(lane, ".log").read_text())
            bare = engine.fake.add_pane(f"editor-{n}", agent="idle")
            code, out, err = engine.run("send", bare, "hello", "--no-wait")
            assert code == 1, (failing, out, err)
            assert engine.fake.table[bare].prompts == [], failing
            assert f"lane {bare}: refused: its assignment record cannot be kept" in err, (failing, err)
    assert not (engine.base / "state" / "lane" / store.PANES).exists()


def test_a_send_with_no_pane_instance_to_key_is_refused_before_anything_is_typed(engine: Engine) -> None:
    """Fail closed (#234 B5): when the provider names no instance for the pane (None, no error: Herdr's answer for a
    shell it cannot see alive), a send to a lane whose start record keeps no identity, or to a bare pane, is refused
    (exit 1, also with --foreground) before anything is typed, though the pane would take the prompt: no send reaches
    the pane without its assignment record."""
    store = engine.modules["assignments"]
    lane_pane = engine.lane("lane-o")  # a start record with no identity: its send asks the provider
    bare = engine.fake.add_pane("editor", agent="idle")
    with mock.patch.object(engine.fake, "pane_instance", return_value=None):
        for target, pane, extra in ((("lane-o", lane_pane, ("--no-wait",)), ("lane-o", lane_pane, ("--foreground",)),
                                     (bare, bare, ("--no-wait",)))):
            code, out, err = engine.run("send", target, "task", *extra)
            assert code == 1, (target, extra, out, err)
            assert engine.fake.table[pane].prompts == [], (target, extra)
            assert ("submit", target) not in engine.fake.calls, (target, extra)
            assert (f"lane {target}: refused: no live pane to key its assignment record to (agent_not_found"
                    in err), (target, err)
            assert "nothing was sent" in err, err
            assert ("send refused: no pane instance to key its assignment record to"
                    in engine.state.state_path(target, ".log").read_text()), target
    assert not (store.lane_meta("lane-o") / store.RECORD).exists()
    assert not (engine.base / "state" / "lane" / store.PANES).exists()


def test_a_moved_lane_with_an_unkeyed_start_record_keys_its_record_by_its_agent(engine: Engine) -> None:
    """A Herdr pane moved to another tab takes a new ID; its agent keeps the lane's name, which the submission
    follows. A start record from before B3 (no server, no instance) names the old ID, which the provider no longer
    knows: the send keys the lane's assignment record to the pane its agent name finds now, so the prompt never goes
    in without one (#234 B5)."""
    if engine.name != "herdr":
        pytest.skip("a Rex block keeps its ID when it moves, and Rex names no agents")
    store = engine.modules["assignments"]
    old = engine.lane("lane-m")
    moved = engine.fake.move(old)
    code, out, err = engine.run("send", "lane-m", "task", "--no-wait")
    assert code == 0, (out, err)
    assert engine.fake.table[moved].prompts == ["task"]
    record, directory = assignment(engine, moved, "lane-m")
    assert directory == store.lane_meta("lane-m")
    assert record is not None and record["target"] == "lane-m", record
    assert record["instance"] == f"fake-{engine.fake.table[moved].instance}", record


def test_close_still_refuses_a_bare_pane(engine: Engine) -> None:
    """A bare pane's assignment record is no start record: close refuses the pane, leaves it open and its record."""
    pane = engine.fake.add_pane("editor", agent="idle")
    assert engine.run("send", pane, "hello", "--no-wait")[0] == 0
    record, _ = assignment(engine, pane)
    assert record is not None
    code, out, err = engine.run("close", pane)
    assert (code, out) == (1, f"{pane}: not started by lane start; close it yourself only if your task created it\n"), err
    assert pane in engine.fake.table and ("close_lane", pane) not in engine.fake.calls
    assert assignment(engine, pane)[0] == record


def test_a_lanes_send_keys_its_record_from_the_start_record_with_no_identity_call(engine: Engine) -> None:
    """`lane start` asks the pane's server and instance once and keeps them in the start record; a send to the lane
    keys its assignment record with them and asks the multiplexer nothing for it. A start record without them (an
    older start) is asked on the send, as a bare pane's."""
    work = engine.base / "work"
    work.mkdir()
    code, out, err = engine.run("start", "lane-s", "--kind", "claude", "--cwd", str(work), "--workspace", "ws1")
    assert code == 0, (out, err)
    pane = engine.fake.named_agent("lane-s")
    assert pane is not None
    record = engine.state.start_record("lane-s")
    assert (record.get("server"), record.get("instance")) == (
        "fake:server-1", f"fake-{engine.fake.table[pane].instance}")
    engine.fake.table[pane].agent = "idle"
    engine.fake.calls.clear()
    code, out, err = engine.run("send", "lane-s", "task", "--no-wait")
    assert code == 0, (out, err)
    identity = [call for call in engine.fake.calls if call[0] in ("server_id", "pane_instance")]
    assert identity == [], engine.fake.calls
    sent, _ = assignment(engine, pane, "lane-s")
    assert sent is not None and (sent["target"], sent["server"], sent["instance"]) == (
        "lane-s", record["server"], record["instance"])
    older = engine.lane("lane-o")  # a start record with no identity
    engine.fake.calls.clear()
    assert engine.run("send", "lane-o", "task", "--no-wait")[0] == 0
    assert ("pane_instance", older) in engine.fake.calls
    assert assignment(engine, older, "lane-o")[0] is not None
