#!/usr/bin/env python3
"""The wait engine on the assignment record (stage 13 B4, #234), in process against the in-memory fake provider, for
each backend in turn (test_lane_generic.py's Engine).

A wait judges by the target's assignment record (its current result path, the send's time) and its caller's cursor
(the result, checkpoints and once-per-send outcomes it was given), writes the record's `delivered` and the cursor only
once the outcome was printed, and keeps a failed outcome in the record for `lane reroute`. The caller is the terminal
the wait runs in (the backend's pane variable here), else --as NAME, else "default".
"""
from __future__ import annotations

import datetime
import hashlib
import importlib
import json
import os
import shutil
import time
import unittest.mock as mock
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

import fake_rex_hygiene as hygiene
import mux_shared
from mux_provider import Event
from test_lane_core import lane_module, no_auto_prune
from test_lane_generic import PANE_ENV, Engine


@pytest.fixture(scope="module", autouse=True)
def _hygiene() -> Iterator[None]:
    hygiene.install()
    with no_auto_prune():
        yield


@pytest.fixture(params=mux_shared.BACKEND_NAMES)
def engine(request: pytest.FixtureRequest, monkeypatch: pytest.MonkeyPatch) -> Iterator[Engine]:
    """The lane engine in process on one backend name, the fake provider standing in for it (test_lane_generic)."""
    base = hygiene.mkdtemp("lane wait record ")
    try:
        yield Engine(request.param, base, monkeypatch)
    finally:
        shutil.rmtree(base, ignore_errors=True)


RESULT = "findings\nRESULT: done\n"


def record_of(engine: Engine, target: str, lane: str | None = None) -> tuple[dict | None, Path]:
    """The target's current assignment record (a bare pane's, or lane `lane`'s) and its directory."""
    store = engine.modules["assignments"]
    pane = engine.fake.named_agent(lane) if lane else target
    where = store.instance_of(engine.fake, pane)
    assert where is not None
    directory = store.lane_meta(lane) if lane else store.pane_meta(where)
    return store.current(directory, where), directory


def as_caller(monkeypatch: pytest.MonkeyPatch, engine: Engine, pane: str | None) -> None:
    """Run the next commands from the terminal `pane` (None: from no terminal, the "default" caller)."""
    variable = PANE_ENV[engine.name]
    if pane is None:
        monkeypatch.delenv(variable, raising=False)
    else:
        monkeypatch.setenv(variable, pane)


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def plain_lane(engine: Engine, lane: str) -> str:
    """A started lane whose sends name no result file (plain contact: its assignment has none): its pane."""
    return engine.lane(lane)


def task(engine: Engine, name: str = "bare-a") -> tuple[str, Path]:
    """A bare agent (no start record) sent a task with a new result file (`send <name> --new-result`: a pane ID cannot
    take one): (its pane, its result file)."""
    pane = engine.fake.add_pane("editor", agent="idle", agent_name=name)
    assert engine.run("send", name, "task", "--no-wait", "--new-result")[0] == 0
    record, _ = record_of(engine, pane)
    assert record is not None and record["result_path"]
    return pane, Path(record["result_path"])


def checkpoint(engine: Engine, lane: str, text: str) -> None:
    """A checkpoint the lane recorded (lane checkpoint's line in its log)."""
    path = engine.state.state_path(lane, ".checkpoints")
    with path.open("a") as handle:
        handle.write(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": "x", "kind": "summary",
                                 "text": text}) + "\n")


def test_wait_rearms_the_current_path_and_never_allocates(engine: Engine) -> None:
    """A wait waits on the target's current assignment path (a bare agent's or a lane's --new-result file) and
    allocates none of its own."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert f"{path} ends with 'RESULT: done'" in out, out
    lane_pane = engine.lane("lane-a")
    assert engine.run("send", "lane-a", "task", "--no-wait", "--new-result")[0] == 0
    record, _ = record_of(engine, lane_pane, "lane-a")
    assert record is not None
    reserved = engine.modules["assignments"].reserved_dir("lane-a")
    assert [entry.name for entry in reserved.iterdir()] == [Path(record["result_path"]).name]
    engine.fake.table[lane_pane].agent = "idle"
    Path(record["result_path"]).write_text(RESULT)
    code, out, err = engine.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert f"{record['result_path']} ends with 'RESULT: done'" in out, out
    assert [entry.name for entry in reserved.iterdir()] == [Path(record["result_path"]).name]  # none allocated


def test_a_result_read_once_is_silent_on_a_late_idle(engine: Engine) -> None:
    """Once a wait printed a result, the record's `delivered` and the caller's cursor hold its digest: a re-armed wait of
    the same caller stays silent on a late idle or done of that result (no second report, no settle) until its bound."""
    pane, path = task(engine)
    path.write_text(RESULT)
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert "ends with 'RESULT: done'" in out, (out, err)
    record, directory = record_of(engine, pane)
    assert record is not None and record["delivered"] == digest(path)
    store = engine.modules["assignments"]
    cursor = store.read_cursor(directory, engine.fake.own, record["send_id"])
    assert (cursor["result"], cursor["kind"]) == (digest(path), "result")
    engine.fake.pending = [Event("state", {pane}, "idle"), Event("state", {pane}, "done")]
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)
    assert "RESULT: done" not in out and "settled" not in out, out


def test_a_result_told_while_the_lane_still_works_leaves_its_settle_to_the_next_wait(engine: Engine) -> None:
    """A wait whose result is there while the lane still works past the settle bound (wait_state's timeout) tells it
    with the lane's state `working` in the caller's cursor, so a re-armed wait of the same caller reports the lane's
    later settle instead of staying silent on a result it took as settled (#234 B5 review)."""
    pane, path = task(engine)
    path.write_text(RESULT)
    engine.fake.table[pane].agent = "working"  # no step left: every wait_state for a settled state times out
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert "ends with 'RESULT: done'" in out and "still working" in out, (out, err)
    record, directory = record_of(engine, pane)
    assert record is not None and record["delivered"] == digest(path)
    cursor = engine.modules["assignments"].read_cursor(directory, engine.fake.own, record["send_id"])
    assert (cursor["result"], cursor["state"]) == (digest(path), "working"), cursor
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "settled" in out, (out, err)
    assert "RESULT: done" not in out, out


def test_an_announced_result_is_returned_by_the_next_wait(engine: Engine) -> None:
    """A result only announced (a notice told the user; no wait printed it) is unread: the next wait returns it at
    once and only then writes it delivered."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    store = engine.modules["assignments"]
    record, directory = record_of(engine, pane)
    assert record is not None
    store.update(directory, store.instance_of(engine.fake, pane), lambda data: data.update(announced=digest(path)))
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
    after, _ = record_of(engine, pane)
    assert after is not None and (after["announced"], after["delivered"]) == (digest(path), digest(path))


def test_a_new_send_clears_announced_and_delivered(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """The lane guard (the pane-state hook's handler) judges a lane by its assignment record: a settled lane's fresh
    result nobody waits for is told to the user once and written `announced` (not `delivered`); a wait then delivers
    it. A new send (a new assignment) clears both digests, so the next result is news again, even with the same
    text."""
    monkeypatch.setenv("LANE_GUARD_SETTLE_S", "0")
    guard = importlib.import_module("mux_lane.guard")  # the hook's handler, on the engine's own modules
    pane = engine.lane("lane-a")

    def settle(path: Path) -> list[str]:
        """The lane writes `path` and settles: the titles of the notices its idle event gave."""
        path.write_text(RESULT)
        engine.fake.table[pane].agent = "idle"
        engine.fake.notices.clear()
        assert guard.hook(engine.fake, "pane.agent_status_changed", pane, "idle") == 0
        return [title for title, *_ in engine.fake.notices]

    nobody = ["Lane lane-a has a result nobody is waiting for"]
    assert engine.run("send", "lane-a", "task", "--no-wait", "--new-result")[0] == 0
    first, _ = record_of(engine, pane, "lane-a")
    assert first is not None
    path = Path(first["result_path"])
    assert settle(path) == nobody
    record, _ = record_of(engine, pane, "lane-a")
    assert record is not None and (record["announced"], record["delivered"]) == (digest(path), None)
    assert settle(path) == []  # told once
    code, out, err = engine.run("wait", "lane-a", "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
    record, _ = record_of(engine, pane, "lane-a")
    assert record is not None and (record["announced"], record["delivered"]) == (digest(path), digest(path))
    assert engine.run("send", "lane-a", "next task", "--no-wait", "--new-result")[0] == 0
    record, _ = record_of(engine, pane, "lane-a")
    assert record is not None and record["send_id"] != first["send_id"]
    assert (record["announced"], record["delivered"]) == (None, None)
    second = Path(record["result_path"])
    assert second != path
    assert settle(second) == nobody  # the same text as the first result's: this assignment's news
    record, _ = record_of(engine, pane, "lane-a")
    assert record is not None and (record["announced"], record["delivered"]) == (digest(second), None)


def test_stale_assignment_data_is_rejected_after_the_pane_id_is_reused(engine: Engine) -> None:
    """A record kept for a pane instance never speaks for the next pane given its ID: the new pane's wait knows no
    result path and settles on its own state."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert f"{path} ends with 'RESULT: done'" in out, (out, err)
    engine.fake.reuse(pane, "editor", agent="idle")
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "settled: idle" in out, (out, err)
    assert str(path) not in out


def test_two_callers_keep_their_own_checkpoint_cursors(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """Each caller gets each checkpoint once: its cursor advances, never another caller's."""
    plain_lane(engine, "lane-c")
    assert engine.run("send", "lane-c", "task", "--no-wait")[0] == 0  # working from here on
    checkpoint(engine, "lane-c", "half way")
    code, out, err = engine.run("wait", "lane-c", "--foreground", "--timeout-min", "0.02")
    assert code == 4 and "CHECKPOINT half way" in out, (out, err)
    code, out, err = engine.run("wait", "lane-c", "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)  # this caller had it
    as_caller(monkeypatch, engine, engine.fake.add_pane("second-coordinator"))
    code, out, err = engine.run("wait", "lane-c", "--foreground", "--timeout-min", "0.02")
    assert code == 4 and "CHECKPOINT half way" in out, (out, err)  # another caller: its own cursor


def test_the_shared_default_caller_replays_rather_than_loses(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """The shared "default" caller (no terminal, no --as: anyone may be it) keeps no cursor: each of its waits is given
    the send's result and checkpoints again, rather than one "default" caller taking them from another; a result
    delivered before is marked so."""
    as_caller(monkeypatch, engine, None)
    pane = plain_lane(engine, "lane-d")
    assert engine.run("send", "lane-d", "task", "--no-wait")[0] == 0
    checkpoint(engine, "lane-d", "half way")
    for _ in range(2):
        code, out, err = engine.run("wait", "lane-d", "--foreground", "--timeout-min", "0.02")
        assert code == 4 and "CHECKPOINT half way" in out, (out, err)  # 4: a checkpoint, the lane still works
    target, path = task(engine)
    engine.fake.table[target].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("wait", target, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "ends with 'RESULT: done'" in out and "already delivered" not in out, (out, err)
    code, out, err = engine.run("wait", target, "--foreground", "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert "ends with 'RESULT: done' (already delivered before: given again)" in out, out
    record, directory = record_of(engine, target)
    assert record is not None and record["delivered"] == digest(path)
    assert not engine.modules["assignments"].cursor_path(directory, "default").exists()
    assert engine.fake.table[pane].agent == "working"


def test_a_result_is_judged_by_its_assignment_not_its_file_time(engine: Engine) -> None:
    """The result file of an assignment is new (allocated, never used before), so its RESULT: line is the assignment's
    whatever the file's time says: one stamped before the send (a clock behind the coordinator's, a copied file) ends
    the wait (#234 B9: the result freshness marker retired)."""
    pane, path = task(engine)
    record, _ = record_of(engine, pane)
    assert record is not None
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    os.utime(path, (record["sent"] - 60, record["sent"] - 60))
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert f"{path} ends with 'RESULT: done'" in out, out


def test_an_old_result_line_is_never_taken_as_fresh(engine: Engine) -> None:
    """With every wait judged by the assignment record, a RESULT: line from before is never news: after an addendum
    (the same assignment, sent again) the result the caller was given is no result of the addendum, so its next wait
    does not end on it (here: it runs to its bound) and judges the lane by its state (a dialog is reported); the
    lane's rewrite with other content is the addendum's answer."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "ends with 'RESULT: done'" in out, (out, err)
    assert engine.run("send", pane, "also this", "--no-wait")[0] == 0
    assert engine.fake.table[pane].agent == "working"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)
    assert "RESULT: done" not in out, out
    engine.fake.table[pane].agent, engine.fake.table[pane].note = "blocked", "allow edits?"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "settled: blocked" in out and "allow edits?" in out, (out, err)
    assert "RESULT: done" not in out, out
    engine.fake.table[pane].note = None
    path.write_text("findings, amended\nRESULT: done\n")
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert f"{path} ends with 'RESULT: done'." in out and "already delivered" not in out, out


def addendum_waits_for_the_lanes_answer(engine: Engine, pane: str, path: Path, old: str) -> None:
    """An addendum sent while the result file ends with `old` (a RESULT: line this caller's cursor does not hold): its
    own wait does not end on it (the lane works on the addendum: it runs to its bound), and the lane's rewrite is the
    addendum's answer."""
    code, out, err = engine.run("send", pane, "use 8080", "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)
    assert old not in out, out
    record, _ = record_of(engine, pane)
    assert record is not None and record["at_send"]["digest"] == digest(path), record  # the file as the send found it
    engine.fake.table[pane].agent = "blocked"  # a dialog, the file unchanged: judged by its state
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "settled: blocked" in out and old not in out, (out, err)
    path.write_text("port 8080 in use\nRESULT: done\n")
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and f"{path} ends with 'RESULT: done'." in out, (out, err)


def test_a_mid_flight_addendum_never_ends_on_the_result_before_it(engine: Engine) -> None:
    """#234 B9 review (blocking 2, case 1): the lane wrote its result just before its caller sent a correction, which
    nobody waited for (this caller's cursor is empty): the addendum's wait does not end on that line (the record's
    `at_send`: the file as the send found it is no result of it)."""
    pane, path = task(engine)
    path.write_text("first pass\nRESULT: done\n")
    addendum_waits_for_the_lanes_answer(engine, pane, path, "first pass")


def test_a_second_caller_answering_a_result_never_gets_it_back(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """#234 B9 review (blocking 2, case 2): one coordinator pane was given `RESULT: BLOCKED`; another pane (its cursor
    empty) answers it without reading it first: its addendum's wait does not end on that BLOCKED line."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text("RESULT: BLOCKED which port?\n")
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "RESULT: BLOCKED which port?" in out, (out, err)
    as_caller(monkeypatch, engine, engine.fake.add_pane("second-coordinator"))
    addendum_waits_for_the_lanes_answer(engine, pane, path, "which port?")


def test_the_default_caller_answering_a_result_never_gets_it_back(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """#234 B9 review (blocking 2, case 3): the shared "default" caller keeps no cursor, yet its addendum's wait over
    the `RESULT: BLOCKED` it was given does not end on it: the record says what the file held at the send."""
    as_caller(monkeypatch, engine, None)
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text("RESULT: BLOCKED which port?\n")
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "RESULT: BLOCKED which port?" in out, (out, err)
    addendum_waits_for_the_lanes_answer(engine, pane, path, "which port?")


def test_a_wait_reports_and_delivers_the_file_as_it_is_once_settled(engine: Engine,
                                                                    monkeypatch: pytest.MonkeyPatch) -> None:
    """#234 B9 review (blocking 2, finished): the lane rewrites its result while the wait lets it settle (here
    `RESULT: done`, then `RESULT: BLOCKED need X`): the wait prints, delivers and judges --close-on-done by one read
    of the file after the settle, never the line it saw first with the digest it read after."""
    waiting = engine.modules["waiting"]
    pane, path = task(engine)
    path.write_text("RESULT: done\n")
    engine.fake.table[pane].agent = "idle"
    settle = waiting.wait_state

    def rewritten(lane: str, states: object, ms: int) -> object:
        if states == waiting.SETTLED_UNTIL:
            path.write_text("RESULT: BLOCKED need X\n")
        return settle(lane, states, ms)
    monkeypatch.setattr(waiting, "wait_state", rewritten)
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02", "--close-on-done")
    assert code == 0 and "ends with 'RESULT: BLOCKED need X'" in out, (out, err)
    assert "'RESULT: done'" not in out and "left open" in out, out
    record, _ = record_of(engine, pane)
    assert record is not None and record["delivered"] == digest(path)
    assert engine.fake.table.get(pane) is not None  # never closed on a BLOCKED result


def test_a_cursor_is_written_only_while_the_record_holds_the_judged_send(engine: Engine) -> None:
    """An older wait committing late never overwrites the cursor its caller keeps for what the record holds now: a
    later send (a new assignment), an addendum (the same one sent again) or a new pane instance holding the ID."""
    delivery, store = engine.modules["delivery"], engine.modules["assignments"]
    own = engine.fake.own

    def later(first: list[str], then: list[str], *, reuse: bool = False) -> None:
        name = f"bare-{len(engine.fake.table)}"  # a name: --new-result needs one
        pane = engine.fake.add_pane("editor", agent="idle", agent_name=name)
        assert engine.run("send", name, *first, "--no-wait")[0] == 0, first
        old = delivery.view(pane, own)
        if reuse:
            engine.fake.reuse(pane, "editor again", agent="idle", agent_name=name)
        assert engine.run("send", name, *then, "--no-wait")[0] == 0, then
        new = delivery.view(pane, own)
        assert new.record is not None and (new.where, new.send_id, new.record_sent()) != (
            old.where, old.send_id, old.record_sent())
        delivery.advance(new, checkpoints={"log": 7, "lines": 0})
        delivery.advance(old, result="0" * 64, line="RESULT: done", state="idle")
        kept = store.read_cursor(new.directory, own, new.send_id)
        assert kept.get("checkpoints") == {"log": 7, "lines": 0} and "result" not in kept, (first, then, reuse, kept)
    later(["task", "--new-result"], ["next", "--new-result"])  # a later send
    later(["task", "--new-result"], ["also this"])  # an addendum
    later(["task", "--new-result"], ["task", "--new-result"], reuse=True)  # a new pane instance


def test_delivered_and_the_cursor_are_written_only_once_the_outcome_is_printed(engine: Engine) -> None:
    """An outcome that could not be printed (nobody reads the wait) writes neither the record's `delivered` nor the
    caller's cursor: the next wait gives the result again, and once printed both hold it."""
    pane, path = task(engine)
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    with mock.patch.object(engine.modules["sending"], "print", side_effect=BrokenPipeError, create=True):
        engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    record, directory = record_of(engine, pane)
    assert record is not None and record["delivered"] is None
    store = engine.modules["assignments"]
    assert store.read_cursor(directory, engine.fake.own, record["send_id"]) == {}
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "ends with 'RESULT: done'" in out, (out, err)
    record, _ = record_of(engine, pane)
    assert record is not None and record["delivered"] == digest(path)
    assert store.read_cursor(directory, engine.fake.own, record["send_id"])["result"] == digest(path)


def test_pre_submit_idle_never_settles_the_wait(engine: Engine) -> None:
    """A settled state its multiplexer stamped before the send's snapshot (the idle before the prompt went in) never
    ends the wait: only a later state does."""
    pane = plain_lane(engine, "lane-p")
    assert engine.run("send", "lane-p", "task", "--no-wait")[0] == 0
    record, _ = record_of(engine, pane, "lane-p")
    assert record is not None and engine.fake.table[pane].agent == "working"
    sent = datetime.datetime.fromtimestamp(record["sent"], datetime.timezone.utc)
    engine.fake.pending = [Event("state", {pane}, "idle", updated_at=sent - datetime.timedelta(seconds=2)),
                           Event("state", {pane}, "blocked", note="pick one",
                                 updated_at=sent + datetime.timedelta(seconds=1))]
    code, out, err = engine.run("wait", "lane-p", "--foreground", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert "settled: blocked" in out and "pick one" in out, out
    assert "settled: idle" not in out


def test_a_reconnect_rescans_after_subscribing(engine: Engine) -> None:
    """A stream that drops mid-wait is subscribed again, then the target is read again: a result written while it
    was down ends the wait, with no fallback to polling."""
    pane, path = task(engine)

    def meanwhile() -> None:  # while the stream is down: the result is written and the agent settles
        path.write_text(RESULT)
        engine.fake.table[pane].agent = "idle"
    engine.fake.drops, engine.fake.on_drop = 1, meanwhile
    engine.fake.calls.clear()
    code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.05")
    assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (out, err)
    subscribed = [index for index, call in enumerate(engine.fake.calls) if call[0] == "events"]
    assert len(subscribed) == 2, engine.fake.calls  # armed, then once again after the drop
    assert any(call[0] == "look" for call in engine.fake.calls[subscribed[1]:]), engine.fake.calls  # read again
    assert "polling" not in engine.state.state_path(pane, ".log").read_text()


def test_idle_on_an_instance_filtered_mux_job_suppresses_settle(engine: Engine) -> None:
    """An idle lane whose own mux-job runs (its owner lane, of this start's generation) is not settled; a job of an
    earlier lane of the same name (another generation) or another lane's does not count."""
    plain_lane(engine, "lane-j")
    assert engine.run("send", "lane-j", "task", "--no-wait")[0] == 0
    engine.fake.table[engine.fake.named_agent("lane-j")].agent = "idle"
    checkouts = engine.modules["checkouts"]  # mux-job status, as `lane` reads it (checkouts.job_rows)
    rows: list[dict[str, Any]] = [
        {"name": "old", "owner_lane": "lane-j", "owner_generation": "gen-earlier", "state": "running"},
        {"name": "theirs", "owner_lane": "lane-k", "owner_generation": "gen-lane-k", "state": "running"},
        {"name": "tests", "owner_lane": "lane-j", "owner_generation": "gen-lane-j", "state": "running",
         "duration_s": 90.0}]
    with mock.patch.object(checkouts, "job_rows", return_value=rows), \
            mock.patch.object(engine.modules["engine"], "own_job", return_value=None):
        code, out, err = engine.run("wait", "lane-j", "--foreground", "--timeout-min", "0.005")
        assert code == 0 and "wait timed out" in out, (out, err)
        assert "own background job pid 0 (mux-job, tests)" in engine.state.state_path("lane-j", ".log").read_text()
        rows.pop()  # only an earlier generation's and another lane's job left
        code, out, err = engine.run("wait", "lane-j", "--foreground", "--timeout-min", "0.02")
        assert code == 0 and "settled: idle" in out, (out, err)


def test_a_quota_failure_is_kept_for_reroute_in_the_assignment_record(engine: Engine) -> None:
    """A failed outcome is kept in the record's `failure` with its quota detail once printed, where `lane reroute`
    reads it; the next send clears it."""
    pane = plain_lane(engine, "lane-q")
    assert engine.run("send", "lane-q", "task", "--no-wait")[0] == 0
    engine.fake.table[pane].agent, engine.fake.table[pane].note = "idle", "usage limit reached"
    quota = engine.modules["quota"]
    spent = {"quota": {"key": "claude/model-a", "until": None, "how": "test", "class": "quota", "origin": "screen"}}
    with mock.patch.object(quota, "on_failure", return_value=(" QUOTA: claude/model-a.", spent)):
        code, out, err = engine.run("wait", "lane-q", "--foreground", "--timeout-min", "0.02")
    assert code == 0 and "settled on a harness error" in out, (out, err)
    record, _ = record_of(engine, pane, "lane-q")
    failure = (record or {}).get("failure") or {}
    assert (failure.get("quota"), failure.get("line")) == (spent["quota"], "usage limit reached"), record
    rerouting = engine.modules["rerouting"]
    assert (rerouting.quota_failure("lane-q") or {}).get("line") == "usage limit reached"
    engine.fake.table[pane].agent, engine.fake.table[pane].note = "idle", None
    assert engine.run("send", "lane-q", "again", "--no-wait")[0] == 0
    record, _ = record_of(engine, pane, "lane-q")
    assert record is not None and record["failure"] is None
    assert rerouting.quota_failure("lane-q") is None


def test_a_pre_submit_idle_read_by_a_look_never_settles_the_wait(engine: Engine) -> None:
    """The idle a look reads (arming, a reconnect, a change) whose report its multiplexer made before the send is the
    pre-submit idle, ignored as a stream's is: the wait ends on the later state, not on it."""
    pane = plain_lane(engine, "lane-l")
    engine.fake.table[pane].steps = ["idle"]  # the prompt went in, the agent has not reported since
    assert engine.run("send", "lane-l", "task", "--no-wait")[0] == 0
    record, _ = record_of(engine, pane, "lane-l")
    assert record is not None and engine.fake.table[pane].agent == "idle"
    engine.fake.table[pane].stamp = record["sent"] - 2
    sent = datetime.datetime.fromtimestamp(record["sent"], datetime.timezone.utc)
    engine.fake.pending = [Event("state", {pane}, "blocked", note="pick one",
                                 updated_at=sent + datetime.timedelta(seconds=1))]
    code, out, err = engine.run("wait", "lane-l", "--foreground", "--timeout-min", "0.05")
    assert code == 0, (out, err)
    assert "settled: blocked" in out and "pick one" in out, out
    assert "settled: idle" not in out


def wrote_then_exited(engine: Engine, pane: str, path: Path) -> None:
    path.write_text(RESULT)
    engine.fake.vanish(pane)


def test_a_result_written_before_the_lane_exits_outranks_gone(engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """A lane writes its result, then exits: the wait gives the result, never "gone", wherever it learns of the exit
    (a stream down meanwhile, the pre-wait for work, the polling round); a polling round that ends on a dialog after
    the result was written gives the result too (result > blocked, as the event wait judges)."""
    fake = engine.fake

    def waited(*how: str, setup: Any) -> None:
        pane, path = task(engine, f"bare-{len(fake.table)}")
        setup(pane, path)
        code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.05")
        assert code == 0 and f"{path} ends with 'RESULT: done'" in out, (how, out, err)
        assert "its pane exited or was closed" not in out, (how, out)

    def reconnect(pane: str, path: Path) -> None:
        fake.drops, fake.on_drop = 1, lambda: wrote_then_exited(engine, pane, path)
    waited("a reconnect", setup=reconnect)

    real = fake.wait_state

    def prewait(pane: str, path: Path) -> None:
        store = engine.modules["assignments"]
        record, directory = record_of(engine, pane)
        where = store.instance_of(fake, pane)
        store.update(directory, where, lambda data: data.update(submitted="unconfirmed"))
        assert record is not None

        def wait_state(target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
            if until == ("working",):  # the pre-wait for work: it writes its result and exits meanwhile
                wrote_then_exited(engine, pane, path)
            return real(target, until, timeout_ms)
        monkeypatch.setattr(fake, "wait_state", wait_state)
    waited("the pre-wait", setup=prewait)
    monkeypatch.setattr(fake, "wait_state", real)

    def polling(pane: str, path: Path) -> None:
        fake.streams = False

        def wait_state(target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
            if until == ("blocked",):  # a polling round: it writes its result and exits meanwhile
                wrote_then_exited(engine, pane, path)
            return real(target, until, timeout_ms)
        monkeypatch.setattr(fake, "wait_state", wait_state)
    waited("the polling round", setup=polling)

    def polling_blocked(pane: str, path: Path) -> None:  # it writes its result, then stops on a dialog
        fake.streams = False

        def wait_state(target: str, until: tuple[str, ...] | None, timeout_ms: int) -> tuple[str | None, str | None]:
            if until == ("blocked",) and not path.exists():
                path.write_text(RESULT)
                fake.table[pane].agent, fake.table[pane].note = "blocked", "allow this?"
            return real(target, until, timeout_ms)
        monkeypatch.setattr(fake, "wait_state", wait_state)
    waited("the polling round, then a dialog", setup=polling_blocked)


def test_a_checkpoint_recorded_before_the_lane_exits_is_given_before_gone(engine: Engine) -> None:
    """A lane records a checkpoint, then exits while the stream is down: the reconnecting wait gives the checkpoint
    (checkpoint > gone, as the engine judges), and only the next wait reports the lane gone."""
    pane = plain_lane(engine, "lane-x")
    assert engine.run("send", "lane-x", "task", "--no-wait")[0] == 0

    def meanwhile() -> None:
        checkpoint(engine, "lane-x", "the last step")
        engine.fake.vanish(pane)
    engine.fake.drops, engine.fake.on_drop = 1, meanwhile
    code, out, err = engine.run("wait", "lane-x", "--foreground", "--timeout-min", "0.05")
    assert code == 4 and "CHECKPOINT the last step" in out, (out, err)
    code, out, err = engine.run("wait", "lane-x", "--foreground", "--timeout-min", "0.05")
    assert "its pane exited or was closed" in out, (out, err)


def test_an_unnamed_bare_pane_with_no_result_file_is_judged_by_the_engine(engine: Engine) -> None:
    """A wait on a bare pane naming no result file still runs the engine: its own mux-job (by its pane, as a bare pane
    has no lane) keeps an idle pane from settling, as a lane's does."""
    pane = engine.fake.add_pane("editor", agent="idle")
    assert engine.run("send", pane, "task", "--no-wait")[0] == 0
    record, _ = record_of(engine, pane)
    assert record is not None and record["result_path"] is None
    engine.fake.table[pane].agent = "idle"
    rows = [{"name": "build", "owner_pane": pane, "state": "running", "duration_s": 5.0}]
    with mock.patch.object(engine.modules["checkouts"], "job_rows", return_value=rows), \
            mock.patch.object(engine.modules["engine"], "own_job", return_value=None):
        code, out, err = engine.run("wait", pane, "--foreground", "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)


def test_a_bare_pane_named_like_a_lane_filters_mux_jobs_by_its_pane() -> None:
    """A bare pane named like a lane (no lane of that name was started here) is no lane: its own mux-job is the one its
    pane runs, never one a lane of that name owns."""
    jobs = lane_module("jobs")
    rows = [{"name": "theirs", "owner_lane": "editor", "owner_generation": "g1", "state": "running"},
            {"name": "mine", "owner_pane": "ws1:p9", "state": "running", "duration_s": 3.0}]
    with mock.patch.object(jobs.checkouts, "job_rows", return_value=rows), \
            mock.patch.object(jobs, "start_record", return_value=None):
        found = jobs.own_mux_job("editor", "ws1:p9", 1.0)
    assert found is not None and found.command == "mine", found


def test_a_watch_over_machines_rearms_in_one_line_only_when_every_reporting_group_names_its_lanes(
        engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """The fan-out's re-arm: one line naming every lane without an ending outcome once every group that reported
    named its lanes; each group's own line kept when one (an older lane there) names none; no re-arm line when no
    group reported (the first one refused: a stale pointer is never re-armed)."""
    forwarding = engine.modules["forwarding"]
    remote = {"machine": "box2", "backend": "herdr", "target": "box2"}
    monkeypatch.setattr(forwarding, "pointer", lambda lane: remote if lane.startswith("far") else None)

    def watched(answers: dict[str, Any]) -> list[str]:
        def call(target: Any, command: Any, **_: Any) -> Any:
            if not target.local:
                time.sleep(0.3)  # the local group answers first
            return answers[command.lanes[0]]
        monkeypatch.setattr(forwarding, "call", call)
        text, _, _ = forwarding.fan_out_watch(["here-a", "far-b"], 1.0)
        return [line for line in text.splitlines() if line.startswith("Re-arm:")]
    answer = forwarding.Answer
    told = answer(4, "CHECKPOINT here-a\nRe-arm: lane watch here-a --timeout-min 1\n", {"rearm": ["here-a"]})
    older = answer(4, "CHECKPOINT far-b\nRe-arm: lane watch far-b --timeout-min 1\n", {})
    assert watched({"here-a": told, "far-b": older}) == ["Re-arm: lane watch here-a --timeout-min 1",
                                                         "Re-arm: lane watch far-b --timeout-min 1"]
    newer = answer(4, "CHECKPOINT far-b\nRe-arm: lane watch far-b --timeout-min 1\n", {"rearm": ["far-b"]})
    assert watched({"here-a": told, "far-b": newer}) == ["Re-arm: lane watch here-a far-b --timeout-min 1"]
    refused = answer(3, "", {"error": "stale", "message": "far-b: not the lane started"})
    local = answer(0, "", None)  # stopped by the first outcome: it told nothing

    def call_refused_first(target: Any, command: Any, **_: Any) -> Any:
        if target.local:
            time.sleep(0.3)
        return {"here-a": local, "far-b": refused}[command.lanes[0]]
    monkeypatch.setattr(forwarding, "call", call_refused_first)
    text, code, _ = forwarding.fan_out_watch(["here-a", "far-b"], 1.0)
    assert code == 1 and "lane watch on box2" in text, text
    assert not [line for line in text.splitlines() if line.startswith("Re-arm:")], text


def test_a_delivery_row_names_its_backend_harness_and_checkpoint_kind(engine: Engine) -> None:
    """The usage log's `deliver` row carries what the canary tally groups by: the backend, the lane's harness kind
    and, for a checkpoint, its kind."""
    plain_lane(engine, "lane-u")
    assert engine.run("send", "lane-u", "task", "--no-wait")[0] == 0
    checkpoint(engine, "lane-u", "half way")
    code, out, err = engine.run("wait", "lane-u", "--foreground", "--timeout-min", "0.02")
    assert code == 4, (out, err)
    log = engine.modules["usage"].path()
    rows = [json.loads(line) for line in log.read_text().splitlines()]
    delivered = [row for row in rows if row.get("ev") == "deliver"]
    assert [(row.get("backend"), row.get("kind"), row.get("outcome"), row.get("checkpoint_kind"))
            for row in delivered] == [(engine.name, engine.state.read_json(
                engine.state.state_path("lane-u", ".lane"))["kind"], "checkpoint", "summary")], delivered


def test_a_watch_on_a_lane_of_another_machine_is_told_its_replacement_apart_from_a_wait(
        engine: Engine, monkeypatch: pytest.MonkeyPatch) -> None:
    """A watch over a lane on another machine keeps the legacy `<lane>.watch` here; its replacement marker beside it is
    `<lane>.watch.replaced`, never the `<lane>.replaced` a wait on that lane is told its replacement by."""
    watching, state = engine.modules["watching"], engine.state
    seen: list[list[Path]] = []

    def fan_out(lanes: list[str], minutes: float) -> tuple[str, int, list]:
        seen.append(list(engine.modules["ctx"].REPLACED_MARKERS))
        return "lane watch: no event", 0, []
    monkeypatch.setattr(watching, "pointer", lambda lane: {"machine": "box2"})
    monkeypatch.setattr(watching, "any_forwarded", lambda lanes: True)
    monkeypatch.setattr(watching, "fan_out_watch", fan_out)
    monkeypatch.setattr(watching, "checked_lane", lambda lane: None)
    code, out, err = engine.run("watch", "far-a", "--foreground", "--timeout-min", "0.01")
    assert code == 0, (out, err)
    assert seen == [[state.state_path("far-a", ".watch.replaced")]], seen
    assert state.state_path("far-a", ".pid").with_suffix(".replaced") not in seen[0]


def test_a_late_commit_of_the_same_caller_never_moves_its_checkpoint_counts_back(engine: Engine) -> None:
    """Two deliveries of one caller for the same send, committed out of order (a wait and a watch): the cursor keeps
    the larger checkpoint counts, so the earlier checkpoint is never given again."""
    delivery, store = engine.modules["delivery"], engine.modules["assignments"]
    pane, _ = task(engine)
    found = delivery.view(pane, engine.fake.own)
    assert delivery.advance(found, checkpoints={"log": 2, "lines": 0})
    assert delivery.advance(found, checkpoints={"log": 1, "lines": 0})  # the older one, committed later
    assert store.read_cursor(found.directory, engine.fake.own, found.send_id)["checkpoints"] == {"log": 2, "lines": 0}
