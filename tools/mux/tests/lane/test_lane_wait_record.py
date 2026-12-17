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
import json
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
from test_lane_core import no_auto_prune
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
    """A started lane whose start record names no result file (its sends name none either): its pane."""
    pane = engine.lane(lane)
    engine.state.update_record(engine.state.state_path(lane, ".lane"), lambda data: data.pop("result_file", None))
    return pane


def checkpoint(engine: Engine, lane: str, text: str) -> None:
    """A checkpoint the lane recorded (lane checkpoint's line in its log)."""
    path = engine.state.state_path(lane, ".checkpoints")
    with path.open("a") as handle:
        handle.write(json.dumps({"time": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "pane": "x", "kind": "summary",
                                 "text": text}) + "\n")


def test_wait_rearms_the_current_path_and_never_allocates(engine: Engine) -> None:
    """A wait with no --until-file waits on the target's current assignment path (a bare pane's --until-file, a lane's
    --new-result file) and allocates none of its own."""
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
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
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
    path.write_text(RESULT)
    engine.fake.table[pane].agent = "idle"
    code, out, err = engine.run("wait", pane, "--foreground", "--until-file", str(path), "--timeout-min", "0.02")
    assert "ends with 'RESULT: done'" in out, (out, err)
    record, directory = record_of(engine, pane)
    assert record is not None and record["delivered"] == digest(path)
    store = engine.modules["assignments"]
    cursor = store.read_cursor(directory, engine.fake.own, record["send_id"])
    assert (cursor["result"], cursor["kind"]) == (digest(path), "result")
    engine.fake.pending = [Event("state", {pane}, "idle"), Event("state", {pane}, "done")]
    code, out, err = engine.run("wait", pane, "--foreground", "--until-file", str(path), "--timeout-min", "0.005")
    assert code == 0 and "wait timed out" in out, (out, err)
    assert "RESULT: done" not in out and "settled" not in out, out


def test_an_announced_result_is_returned_by_the_next_wait(engine: Engine) -> None:
    """A result only announced (a notice told the user; no wait printed it) is unread: the next wait returns it at
    once and only then writes it delivered."""
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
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


def test_stale_assignment_data_is_rejected_after_the_pane_id_is_reused(engine: Engine) -> None:
    """A record kept for a pane instance never speaks for the next pane given its ID: the new pane's wait knows no
    result path and settles on its own state."""
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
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
    """A caller whose cursor never had a result (the shared "default", or any other) is given it again, marked as
    delivered before, rather than never: a duplicate at worst, never a loss."""
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
    engine.fake.table[pane].agent = "idle"
    path.write_text(RESULT)
    code, out, err = engine.run("wait", pane, "--foreground", "--until-file", str(path), "--timeout-min", "0.02")
    assert "ends with 'RESULT: done'" in out and "already delivered" not in out, (out, err)
    as_caller(monkeypatch, engine, None)
    code, out, err = engine.run("wait", pane, "--foreground", "--until-file", str(path), "--timeout-min", "0.02")
    assert code == 0, (out, err)
    assert "ends with 'RESULT: done' (already delivered before, not to this caller: given again)" in out, out
    record, directory = record_of(engine, pane)
    assert record is not None
    assert engine.modules["assignments"].read_cursor(directory, "default", record["send_id"])["result"] == digest(path)


def test_delivered_and_the_cursor_are_written_only_once_the_outcome_is_printed(engine: Engine) -> None:
    """An outcome that could not be printed (nobody reads the wait) writes neither the record's `delivered` nor the
    caller's cursor: the next wait gives the result again, and once printed both hold it."""
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0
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
    pane = engine.fake.add_pane("editor", agent="idle")
    path = engine.base / "task.md"
    assert engine.run("send", pane, "task", "--no-wait", "--until-file", str(path))[0] == 0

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
